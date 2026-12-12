package replica

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

// Build the registry before exposing it under its permanent name. A legacy
// replica keeps its original private copy if the import fails.
func prepareStore(private, store, offerID string, create []mimePolicy) error {
	_, legacyErr := os.Stat(filepath.Join(private, "registry.git", "HEAD"))
	migrationID := digest([]byte(private))

	if st, err := os.Lstat(store); err == nil {
		if len(create) > 0 {
			return errors.New("repository already exists; use Attach repository")
		}
		if legacyErr == nil {
			marker, err := os.ReadFile(filepath.Join(store, "migration-source"))
			if err != nil || string(marker) != migrationID {
				return errors.New("choose a folder without another repository for migration")
			}
		}
		if !st.IsDir() {
			return errors.New(".muh-disk must be a directory")
		}
		if _, err := os.Stat(filepath.Join(store, "registry.git", "HEAD")); err != nil {
			return fmt.Errorf("unrecognized repository metadata: %w", err)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(store), ".muh-disk-init-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if legacyErr == nil {
		src := filepath.Join(private, "registry.git")
		if err := os.CopyFS(filepath.Join(tmp, "registry.git"), os.DirFS(src)); err != nil {
			return err
		}
	} else if !os.IsNotExist(legacyErr) {
		return legacyErr
	}
	if _, err := os.Stat(filepath.Join(tmp, "registry.git", "HEAD")); os.IsNotExist(err) {
		// Android reports a synthetic owner on shared storage. Initialize Git
		// privately, then open the exact bare repository in the chosen folder.
		seed, err := os.MkdirTemp(private, "git-init-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(seed)
		if err = gitdb.DB(seed).Init(); err != nil {
			return err
		}
		if err = os.CopyFS(filepath.Join(tmp, "registry.git"), os.DirFS(seed)); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if legacyErr == nil {
		if err = os.WriteFile(filepath.Join(tmp, "migration-source"), []byte(migrationID), 0600); err != nil {
			return err
		}
	}
	if len(create) > 0 {
		if legacyErr == nil {
			return errors.New("cannot change MIME rules during migration")
		}
		if err = os.WriteFile(filepath.Join(tmp, "mime-rules"), []byte(create[0].rules), 0600); err != nil {
			return err
		}
	}
	if offerID != "" {
		if err := os.WriteFile(filepath.Join(tmp, "repository-id"), []byte(offerID), 0600); err != nil {
			return err
		}
	}
	return os.Rename(tmp, store)
}

func (r *Repo) restoreReviewFiles() error {
	if len(r.drafts) == 0 {
		return nil
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	for p, d := range r.drafts {
		if d.Remove {
			continue
		}
		id, err := diskID(root, p)
		if err != nil {
			return err
		}
		if id == "" {
			if err = r.writeEntry(root, p, d.Data, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

type treeSnapshot struct {
	mimePolicy
	choices    map[string]choice
	head       string
	entries    map[string][]byte
	folders    []string // Direct Git subtrees for a single-folder snapshot.
	drafts     map[string]Draft
	byDir      map[string][]string
	identities map[string]stageIdentity
	previous   map[string]string
}

func (r *Repo) snapshot() (s treeSnapshot, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s.head, err = r.db.Ref("HEAD")
	if err != nil {
		return
	}
	s.entries, err = r.db.Entries("HEAD")
	if err != nil {
		return
	}
	err = r.localSnapshotLocked(&s)
	s.previous = maps.Clone(s.previous)
	return
}

// Called under treeMu and mu. Choices and drafts are replaced on edit.
func (r *Repo) localSnapshotLocked(s *treeSnapshot) error {
	s.mimePolicy = r.mimePolicy
	s.choices = r.choices
	s.drafts = r.drafts
	var err error
	s.previous, err = r.baselineView()
	return err
}

// Read-only view shared by directory readers and download workers.
func (r *Repo) baselineView() (map[string]string, error) {
	r.baselineMu.Lock()
	defer r.baselineMu.Unlock()
	if r.baseline != nil {
		return r.baseline, nil
	}
	m := map[string]string{}
	err := readJSON(filepath.Join(r.Root, "checkout.json"), &m)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("invalid checkout baseline")
	}
	r.baseline = m
	return m, nil
}

func (r *Repo) checkoutBaseline() (map[string]string, error) {
	m, err := r.baselineView()
	return maps.Clone(m), err
}

// Writers hold treeMu (or run before startup). Publish only after durable replacement.
func (r *Repo) saveBaseline(m map[string]string) error {
	r.baselineMu.Lock()
	defer r.baselineMu.Unlock()
	if err := writeJSON(filepath.Join(r.Root, "checkout.json"), m); err != nil {
		r.baseline = nil
		return err
	}
	r.baseline = maps.Clone(m)
	return nil
}

// Recognize a completed local commit even if the app stopped before saving
// the checkout baseline and clearing its review.
func (r mimePolicy) recordStaged(baseline map[string]string, entries map[string][]byte, drafts map[string]Draft) error {
	for p, d := range drafts {
		if !d.Staged {
			continue
		}
		b, ok := entries[p]
		if d.Remove && !ok {
			if !strings.HasPrefix(baseline[p], retiredPrefix) {
				delete(baseline, p)
			}
		} else if !d.Remove && ok && bytes.Equal(b, d.Data) {
			id, err := r.contentID(p, b)
			if err != nil {
				return err
			}
			baseline[p] = id
		}
	}
	return nil
}

func (r mimePolicy) contentID(p string, b []byte) (string, error) {
	n, blob, err := r.parseNode(p, b)
	if blob {
		return n.SHA256, err
	}
	return digest(b), err
}

// Keep links out of the virtual tree. os.Root also confines each operation
// if another process replaces a parent directory during the operation.
var errFileType = errors.New("path has a different file type")

func openRegular(root *os.Root, p string) (*os.File, error) {
	var scan reviewScan
	defer scan.closeParent()
	return scan.openSibling(root, p)
}
func fileDigest(f *os.File) (string, int64, error) {
	h := sha256.New()
	size, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), size, err
}

func diskID(root *os.Root, p string) (string, error) {
	f, err := openRegular(root, p)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	id, _, err := fileDigest(f)
	return id, err
}

type WorkFile struct {
	Modified             time.Time // Zero for an entry without a local modification time.
	Path, State, Pending string
	HasStage             bool
	Directory            bool
}

const (
	Unstaged  = "Unstaged"
	Present   = "Present"
	Removed   = "Removed"
	Staged    = "Staged"
	Waiting   = "Waiting for sync"
	PendingGC = "Pending GC"
)

func (s treeSnapshot) state(p, id string) (string, error) {
	b, tracked := s.entries[p]
	if d, ok := s.drafts[p]; ok && d.Staged {
		if d.Remove {
			return Removed, nil
		}
		staged, err := s.contentID(p, d.Data)
		if err != nil {
			return "", err
		}
		if staged == id {
			return Staged, nil
		}
	}
	if !tracked {
		if _, pending := s.drafts[p]; !pending && id != "" && s.previous[p] == retiredPrefix+id {
			return PendingGC, nil
		}
		return Unstaged, nil
	}
	want := s.identities[p].content
	if want == "" {
		var err error
		want, err = s.contentID(p, b)
		if err != nil {
			return "", err
		}
	}
	if id == want {
		return Present, nil
	}
	if id != "" && checkedOutHash(s.previous[p]) == id {
		return Waiting, nil
	}
	if id == "" {
		if s.previous[p] == "" {
			return Waiting, nil
		}
		return Removed, nil
	}
	return Unstaged, nil
}

func skipDir(name string) bool {
	return transferTempName(name) || strings.HasPrefix(name, ".muh-disk-init-") || strings.EqualFold(name, ".git") || strings.EqualFold(name, ".muh-disk")
}

// Group tracked paths by immediate parent once, including missing directories.
func (s *treeSnapshot) groupPaths() {
	s.byDir = map[string][]string{}
	seen := map[string]bool{}
	add := func(p string) {
		for !seen[p] {
			seen[p] = true
			parent := path.Dir(p)
			if parent == "." {
				parent = ""
			}
			s.byDir[parent] = append(s.byDir[parent], p)
			if parent == "" {
				break
			}
			p = parent
		}
	}
	for p := range s.entries {
		add(p)
	}
	for p := range s.drafts {
		add(p)
	}
}

func (s treeSnapshot) directoryItems(root *os.Root, dir string) (map[string]WorkFile, error) {
	items := map[string]WorkFile{}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	add := func(p string) {
		rel, ok := strings.CutPrefix(p, prefix)
		if !ok {
			return
		}
		name, _, nested := strings.Cut(rel, "/")
		full := prefix + name
		items[full] = WorkFile{Path: full, Directory: nested || items[full].Directory}
	}
	for _, folder := range s.folders {
		items[folder] = WorkFile{Path: folder, Directory: true}
	}
	if s.byDir != nil {
		for _, p := range s.byDir[dir] {
			items[p] = WorkFile{Path: p, Directory: len(s.byDir[p]) != 0}
		}
	} else {
		for p := range s.entries {
			add(p)
		}
		for p := range s.choices {
			add(p)
		}
		for p := range s.drafts {
			add(p)
		}
	}
	folder := dir
	if folder == "" {
		folder = "."
	}
	var nodes []fs.DirEntry
	directory, err := openWorkDir(root, folder)
	if err == nil {
		nodes, err = directory.ReadDir(-1)
		directory.Close()
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, n := range nodes {
		if len(prefix+n.Name()) > 2048 && !skipDir(n.Name()) {
			return nil, fmt.Errorf("repository path exceeds 2048 bytes: %s", prefix+n.Name())
		}
		if skipDir(n.Name()) || !safePath(prefix+n.Name()) || n.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !n.IsDir() && !n.Type().IsRegular() {
			continue
		}
		items[prefix+n.Name()] = WorkFile{Path: prefix + n.Name(), Directory: n.IsDir()}
	}
	return items, nil
}

func (s treeSnapshot) browse(root *os.Root, dir string, scan *reviewScan, buf []byte) ([]WorkFile, error) {
	items, err := s.directoryItems(root, dir)
	if err != nil {
		return nil, err
	}
	var out []WorkFile
	for _, f := range items {
		if scan != nil {
			if err := scan.check(); err != nil {
				return nil, err
			}
			if !f.Directory {
				scan.files++
			}
		}
		if c, selected := s.choices[f.Path]; selected {
			preview, err := s.reviewFile(f.Path, c.Observed.Hash)
			if err != nil {
				return nil, err
			}
			out = append(out, preview)
			continue
		}
		if !f.Directory {
			var id string
			if _, tracked := s.entries[f.Path]; tracked || s.drafts[f.Path].Staged || strings.HasPrefix(s.previous[f.Path], retiredPrefix) {
				if scan != nil {
					var o observation
					o, err = scan.observe(root, f.Path, buf)
					id = o.Hash
				} else {
					id, err = diskID(root, f.Path)
				}
				if err != nil {
					return nil, err
				}
			}
			f, err = s.reviewFile(f.Path, id)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Directory != out[j].Directory {
			return out[i].Directory
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

// FolderContents keeps the paths offered by one Browse folder menu. Directories
// are recorded before their children so cleanup can visit them in reverse.
type FolderContents struct {
	Files       []WorkFile
	directories []string
}

func (r *Repo) FolderContents(dir string) (*FolderContents, error) {
	return r.FolderContentsContext(r.ctx, dir)
}

// Pin the Git revision and review state, then release the working tree
// before walking the subtree. SelectFiles checks the paths again on tap.
func (r *Repo) folderSnapshot(ctx context.Context) (s treeSnapshot, err error) {
	if err = r.lockReview(ctx, "Folder actions"); err != nil {
		return
	}
	defer r.treeMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return
	}
	s.head, err = r.db.Ref("HEAD")
	if err == nil {
		err = r.localSnapshotLocked(&s)
	}
	return
}

func (r *Repo) FolderContentsContext(ctx context.Context, dir string) (*FolderContents, error) {
	if !workFolderPath(dir) {
		return nil, errors.New("choose a repository folder")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s, err := r.folderSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	scan := reviewScan{ctx: ctx, repo: r, phase: "Folder actions", siblings: true, nextReport: time.Now().Add(5 * time.Second)}
	defer scan.closeParent()
	buf := make([]byte, chunkSize)
	var contents FolderContents
	queue := []string{dir}
	for len(queue) > 0 {
		dir = queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.head != "" {
			r.mu.Lock()
			s.entries, s.folders, err = r.db.Directory(ctx, s.head, dir)
			r.mu.Unlock()
			if err != nil {
				return nil, err
			}
		}
		rows, err := s.browse(root, dir, &scan, buf)
		if err != nil {
			return nil, err
		}
		contents.directories = append(contents.directories, dir)
		for _, row := range rows {
			if row.Directory {
				if workFolderPath(row.Path) {
					queue = append(queue, row.Path)
				}
			} else {
				contents.Files = append(contents.Files, row)
			}
		}
	}
	return &contents, nil
}

func (r *Repo) FolderFiles(dir string) ([]WorkFile, error) {
	contents, err := r.FolderContents(dir)
	if err != nil {
		return nil, err
	}
	return contents.Files, nil
}

func (f WorkFile) Actions() []string {
	var actions []string
	switch f.State {
	case Unstaged, PendingGC:
		actions = []string{"Add", "Delete"}
	case Present:
		actions = []string{"Remove"}
	case Removed:
		actions = []string{"Restore", "Delete"}
	}
	if f.HasStage && f.State != Removed {
		actions = append(actions, "Unstage")
	}
	return actions
}

// Notes retain their inline bytes. A staged blob retains only its identity.
func (r *Repo) capture(root *os.Root, p string) ([]byte, error) {
	return r.captureReview(root, p, nil, "")
}

func (r *Repo) captureReview(root *os.Root, p string, scan *reviewScan, expected string) ([]byte, error) {
	var f *os.File
	var err error
	if scan != nil && scan.siblings {
		f, err = scan.openSibling(root, p)
	} else {
		f, err = openRegular(root, p)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, e := f.Stat(); e != nil {
		return nil, e
	} else if st.Size() > maxBlobSize {
		return nil, fmt.Errorf("%s exceeds the 8 MiB blob manifest limit", p)
	}
	var src io.Reader = f
	if scan != nil {
		src = reviewReader{f, scan}
	}
	b, n, raw, err := r.encodeEntry(p, src, "")
	if err != nil {
		return nil, err
	}
	if raw != nil {
		if expected != "" && n.SHA256 != expected {
			return nil, errors.New("changed since selection")
		}
		if err := r.recordVerified(root, p, n, raw); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (r *Repo) saveReview(head string, fn func(map[string]Draft) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now, err := r.db.Ref("HEAD")
	if err != nil {
		return err
	}
	if now != head {
		return errors.New("HEAD changed. Review the folder again")
	}
	return r.updateDrafts(fn)
}

func (r *Repo) StageAll() error {
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := r.reconcile(fileDigest); err != nil {
		return err
	}
	s, err := r.snapshot()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	next := map[string]Draft{}
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if skipDir(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !safePath(p) {
			return fmt.Errorf("unsupported repository path %q", p)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unsupported file %q", p)
		}
		seen[p] = true
		id, err := diskID(root, p)
		if err != nil {
			return err
		}
		if b, ok := s.entries[p]; ok {
			want, err := r.contentID(p, b)
			if err != nil {
				return err
			}
			if want == id || checkedOutHash(s.previous[p]) == id && id != "" {
				return nil
			}
		} else if s.previous[p] == retiredPrefix+id && id != "" {
			// A removal left these verified bytes for manual GC. An explicit
			// Add can still return this path to the registry.
			if _, pending := s.drafts[p]; !pending {
				return nil
			}
		}
		b, err := r.capture(root, p)
		if err != nil {
			return err
		}
		captured, err := r.contentID(p, b)
		if err != nil {
			return err
		}
		if captured != id {
			return fmt.Errorf("%s changed during staging", p)
		}
		next[p] = Draft{Data: b, Staged: true, Base: entryID(s.entries, p)}
		return nil
	})
	if err != nil {
		return err
	}
	for p, b := range s.entries {
		if !seen[p] && s.previous[p] != "" {
			if n, blob, err := r.parseNode(p, b); err != nil {
				return err
			} else if blob {
				if err := r.index.forgetResidence(p, n.SHA256); err != nil {
					return err
				}
			}
			next[p] = Draft{Staged: true, Remove: true, Base: entryID(s.entries, p)}
		}
	}
	err = r.saveReview(s.head, func(m map[string]Draft) error {
		clear(m)
		for p, d := range next {
			m[p] = d
		}
		return nil
	})
	if err == nil {
		r.event("result", fmt.Sprintf("Staged %d file changes", len(next)))
	}
	return err
}

func (r *Repo) FileAction(p, action string) error {
	if action == "Remove" {
		return r.RemoveTracked([]string{p})
	}
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	id, err := diskID(root, p)
	if err != nil {
		return err
	}
	s, err := r.snapshot()
	if err != nil {
		return err
	}
	state, err := s.state(p, id)
	if err != nil {
		return err
	}
	b, tracked := s.entries[p]
	d := Draft{Staged: true, Base: entryID(s.entries, p)}
	keep := true
	switch {
	case action == "Add" && (state == Unstaged || state == PendingGC) && id != "":
		d.Data, err = r.capture(root, p)
		if err == nil {
			captured, e := r.contentID(p, d.Data)
			if e != nil {
				return e
			}
			if captured != id {
				return fmt.Errorf("%s changed during staging", p)
			}
		}
	case action == "Restore" && state == Removed && tracked:
		keep = false
	case action == "Unstage" && (s.drafts[p].Staged && !s.drafts[p].Remove):
		keep = false
	case action == "Delete" && (state == Removed || state == Unstaged || state == PendingGC):
		d.Remove = true
		keep = tracked
	default:
		return fmt.Errorf("%s is unavailable for %s", action, state)
	}
	if err != nil {
		return err
	}
	restoreFromPeer := false
	err = r.saveReview(s.head, func(m map[string]Draft) error {
		// Check HEAD before applying an action to the user's file.
		switch {
		case action == "Restore" && id == "":
			if err := r.writeEntry(root, p, b, ""); err != nil {
				if !errors.Is(err, errMissingBlock) {
					return err
				}
				// The owner requested these bytes again. An empty checkout
				// baseline lets the normal worker fetch them into the missing path.
				if err := r.invalidateCheckoutLocked(s.head); err != nil {
					return err
				}
				delete(s.previous, p)
				if err := r.saveBaseline(s.previous); err != nil {
					return err
				}
				restoreFromPeer = true
			}
		case action == "Delete" && id != "":
			if err := r.index.forgetResidence(p, id); err != nil {
				return err
			}
			if strings.HasPrefix(s.previous[p], retiredPrefix) {
				// Explicit deletion retires this claim on the path. A new
				// file the owner creates here must survive a later GC.
				delete(s.previous, p)
				if err := r.saveBaseline(s.previous); err != nil {
					return err
				}
			}
			info, err := removeVerified(root, p, id)
			if err != nil {
				return err
			}
			if info == nil {
				return fmt.Errorf("%s changed before deletion", p)
			}
			r.event("done", fmt.Sprintf("Deleted local file · %s · %d bytes · SHA-256 %s", p, info.Size(), id))
			pruneEmptyParents(root, path.Dir(p))
		}
		if keep {
			m[p] = d
		} else {
			delete(m, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if restoreFromPeer {
		r.mu.Lock()
		if j := r.jobs[p]; j != nil {
			if j.cancel != nil {
				j.cancel()
			}
			delete(r.jobs, p)
		}
		r.mu.Unlock()
		r.event("waiting", "Cancelled removal. Requested a copy from peers · "+p)
		r.requestCheckout()
	} else if action == "Delete" && tracked {
		r.event("info", "Staged Git removal · "+p)
	} else if action != "Delete" {
		r.event("info", action+" · "+p)
	}
	return nil
}

func (r *Repo) requestCheckout() {
	select {
	case r.checkout <- struct{}{}:
	default:
	}
}
func (r *Repo) checkoutLoop() {
	defer r.checkoutWG.Done()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.checkout:
			if err := r.checkoutFiles(); err != nil {
				head, _ := r.Heads()
				r.peerWake.fail(head, err)
				r.event("error", "Update shared folder: "+err.Error())
			}
		}
	}
}

func (r *Repo) checkoutFiles() error {
	r.peerWake.startWork()
	defer r.peerWake.endWork()
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	return r.reconcile(fileDigest)
}

// An explicit restore may need network bytes without changing Git HEAD.
// Make the existing verified-content checkpoint durable across a restart.
func (r *Repo) invalidateCheckoutLocked(head string) error {
	if head == "" || *r.checkpoint.Load() != head {
		return nil
	}
	if err := r.db.ClearCheckpoint(); err != nil {
		return err
	}
	empty := ""
	r.checkpoint.Store(&empty)
	r.peerWake.notify()
	return nil
}

func (r *Repo) markCheckpointMigratedLocked() error {
	if r.cfg.CheckoutCheckpointMigrated {
		return nil
	}
	cfg := r.cfg
	cfg.CheckoutCheckpointMigrated = true
	err := r.saveCfg(cfg)
	r.peerWake.notify()
	return err
}

func (r *Repo) reconcile(read digestFile) error {
	progress := r.progress("Updating transfer status · reading Git entries", 5*time.Second)
	defer progress.close()
	stats := checkoutPass{digest: read}
	s, err := r.checkoutSnapshot(&stats, func(done, total int) {
		progress.update("Updating transfer status · reading Git entries", done, total, false)
	})
	if err != nil {
		return err
	}
	r.mu.Lock()
	ready := s.head != "" && r.target == s.head
	r.mu.Unlock()
	if !ready {
		return nil
	}
	gitDone := time.Now()
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	baseline := s.previous
	if err = r.recordStaged(baseline, s.entries, s.drafts); err != nil {
		return err
	}
	progress.update("Updating transfer status · checking removals", 0, 0, false)
	changed := false
	for p, old := range baseline {
		if _, ok := s.entries[p]; ok {
			continue
		}
		if strings.HasPrefix(old, retiredPrefix) {
			// Keep the author's working blob for explicit GC. Peer removals
			// continue to clear a matching checkout.
			continue
		}
		if d, ok := s.drafts[p]; ok && !d.Remove {
			continue
		}
		if err := r.index.forgetResidence(p, old); err != nil {
			return err
		}
		info, err := removeVerified(root, p, old)
		switch {
		case os.IsNotExist(err):
			pruneEmptyParents(root, path.Dir(p))
		case err != nil:
			return err
		case info != nil:
			pruneEmptyParents(root, path.Dir(p))
			r.event("done", fmt.Sprintf("Applied incoming Git removal · %s · %d bytes · SHA-256 %s", p, info.Size(), old))
		default:
			r.event("warning", "Incoming Git removal kept a changed local file · "+p)
		}
		delete(baseline, p)
		changed = true
	}
	_, checkpoint := r.Heads()
	blobsReady := true
	checked := 0
	for p, b := range s.entries {
		progress.update("Updating transfer status · checking files", checked, len(s.entries), false)
		checked++
		if !safePath(p) {
			return fmt.Errorf("invalid path %q", p)
		}
		if d := s.drafts[p]; d.Staged && d.Remove {
			continue
		}
		verified := r.checked[p]
		want := verified.hash
		old := baseline[p]
		if verified.node != nil {
			n := *verified.node
			ready, err := r.reconcileBlob(root, p, n, s.head, checkpoint, checkedOutHash(old), &stats)
			if err != nil {
				return err
			}
			if !ready {
				blobsReady = false
			} else if old != want {
				baseline[p] = want
				changed = true
			}
			continue
		}
		if old == want {
			continue
		}
		current, err := diskID(root, p)
		if errors.Is(err, errFileType) {
			r.event("warning", "Kept local file type · "+p)
			baseline[p] = want
			changed = true
			continue
		}
		if err != nil {
			return err
		}
		if current == old && current != want {
			if err = r.writeEntry(root, p, b, current); err != nil {
				return err
			}
		} else if current != want {
			r.event("warning", "Kept local change · "+p)
		}
		baseline[p] = want
		changed = true
	}
	filesDone := time.Now()
	if checkpoint != s.head || filesDone.Sub(progress.start) >= time.Second {
		r.event("detail", fmt.Sprintf("Checkout %.8s · Git %s · Git entries read %d (%d bytes), reused %d · local checks %s · blobs hashed %d (%d bytes), digests reused %d",
			s.head, gitDone.Sub(progress.start).Round(time.Millisecond), stats.gitRead, stats.gitBytes, stats.gitReused,
			filesDone.Sub(gitDone).Round(time.Millisecond), stats.hashed, stats.hashedBytes, stats.reused))
	}
	progress.update("Updating transfer status · saving checkpoint", checked, len(s.entries), false)
	if changed {
		if err = r.saveBaseline(baseline); err != nil {
			return err
		}
		r.revision.Add(1)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	head, err := r.db.Ref("HEAD")
	if err != nil {
		return err
	}
	if head != s.head || r.target != head {
		return nil
	}
	if !blobsReady {
		if err := r.invalidateCheckoutLocked(head); err != nil {
			return err
		}
	}
	for _, j := range r.jobs {
		if j.State == "Failed" || j.State == "Cancelled" {
			r.peerWake.fail(head, fmt.Errorf("%s: %s", j.Path, j.State))
			return nil
		}
		if j.State != "Complete" {
			blobsReady = false
		}
	}
	if !blobsReady {
		return nil
	}
	old, err := r.db.Ref(gitdb.Checkpoint)
	if err != nil {
		return err
	}
	if old != head {
		if err = r.db.SetRef(gitdb.Checkpoint, head); err != nil {
			return err
		}
		r.checkpoint.Store(&head)
		r.peerWake.notify()
		r.revision.Add(1)
		message := fmt.Sprintf("Checkout complete · %.8s", head)
		if count, sample, countErr := r.db.ChangedFiles(old, head); countErr == nil {
			message = fmt.Sprintf("Checkout complete · %d changed paths", count)
			if len(sample) > 0 {
				message += " · " + strings.Join(sample, ", ")
			}
			if count > len(sample) {
				message += fmt.Sprintf(" (+%d)", count-len(sample))
			}
			message += fmt.Sprintf(" · %.8s", head)
		}
		r.event("result", message)
	}
	return r.markCheckpointMigratedLocked()
}
