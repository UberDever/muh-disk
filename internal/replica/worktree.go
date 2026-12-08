package replica

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

// Build the registry before exposing it under its permanent name. A legacy
// replica keeps its original private copy if the import fails.
func prepareStore(private, store string) error {
	_, legacyErr := os.Stat(filepath.Join(private, "registry.git", "HEAD"))
	migrationID := digest([]byte(private))

	if st, err := os.Lstat(store); err == nil {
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
	for _, name := range []string{"registry.git", "blocks", "files"} {
		src := filepath.Join(private, name)
		if _, err := os.Stat(src); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.CopyFS(filepath.Join(tmp, name), os.DirFS(src)); err != nil {
			return err
		}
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
	head     string
	entries  map[string][]byte
	drafts   map[string]Draft
	previous map[string]string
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
	s.drafts = make(map[string]Draft, len(r.drafts))
	for p, d := range r.drafts {
		s.drafts[p] = d
	}
	s.previous, err = r.checkoutBaseline()
	return
}

func (r *Repo) checkoutBaseline() (map[string]string, error) {
	m := map[string]string{}
	err := readJSON(filepath.Join(r.Root, "checkout.json"), &m)
	if os.IsNotExist(err) {
		err = nil
	}
	return m, err
}

// Recognize a completed local commit even if the app stopped before saving
// the checkout baseline and clearing its review.
func recordStaged(baseline map[string]string, entries map[string][]byte, drafts map[string]Draft) error {
	for p, d := range drafts {
		if !d.Staged {
			continue
		}
		b, ok := entries[p]
		if d.Remove && !ok {
			delete(baseline, p)
		} else if !d.Remove && ok && bytes.Equal(b, d.Data) {
			id, err := contentID(p, b)
			if err != nil {
				return err
			}
			baseline[p] = id
		}
	}
	return nil
}

func contentID(p string, b []byte) (string, error) {
	n, blob, err := parseNode(p, b)
	if blob {
		return n.SHA256, err
	}
	return digest(b), err
}

// Keep links out of the virtual tree. os.Root also confines each operation
// if another process replaces a parent directory during the operation.
var errFileType = errors.New("path has a different file type")

func diskID(root *os.Root, p string) (string, error) {
	if !safePath(p) {
		return "", fmt.Errorf("invalid file path %q", p)
	}
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		info, err := root.Lstat(d)
		if os.IsNotExist(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%s: %w", d, errFileType)
		}
	}
	st, err := root.Lstat(p)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s: %w", p, errFileType)
	}
	f, err := root.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type WorkFile struct {
	Path, State string
	HasStage    bool
	Directory   bool
}

const (
	Unstaged = "Unstaged"
	Present  = "Present"
	Removed  = "Removed"
	Staged   = "Staged"
	Waiting  = "Waiting for sync"
)

func (s treeSnapshot) state(p, id string) (string, error) {
	b, tracked := s.entries[p]
	if d, ok := s.drafts[p]; ok && d.Staged {
		if d.Remove {
			return Removed, nil
		}
		staged, err := contentID(p, d.Data)
		if err != nil {
			return "", err
		}
		if staged == id {
			return Staged, nil
		}
	}
	if !tracked {
		return Unstaged, nil
	}
	want, err := contentID(p, b)
	if err != nil {
		return "", err
	}
	if id == want {
		return Present, nil
	}
	if id != "" && s.previous[p] == id {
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
	return strings.HasPrefix(name, ".muh-disk-init-") || strings.EqualFold(name, ".git") || strings.EqualFold(name, ".muh-disk")
}

// Browse reads just this directory. Metadata retains entries whose local
// files are missing, including files that are still in transit.
func (r *Repo) Browse(dir string) ([]WorkFile, error) {
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	if dir != "" && !safePath(dir) {
		return nil, errors.New("invalid folder")
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s, err := r.snapshot()
	if err != nil {
		return nil, err
	}
	return s.browse(root, dir)
}

func (s treeSnapshot) browse(root *os.Root, dir string) ([]WorkFile, error) {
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
	for p := range s.entries {
		add(p)
	}
	for p := range s.drafts {
		add(p)
	}
	folder := dir
	if folder == "" {
		folder = "."
	}
	nodes, err := fs.ReadDir(root.FS(), folder)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, n := range nodes {
		if skipDir(n.Name()) || !safePath(prefix+n.Name()) || n.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !n.IsDir() && !n.Type().IsRegular() {
			continue
		}
		items[prefix+n.Name()] = WorkFile{Path: prefix + n.Name(), Directory: n.IsDir()}
	}
	var out []WorkFile
	for _, f := range items {
		if !f.Directory {
			var id string
			if _, tracked := s.entries[f.Path]; tracked || s.drafts[f.Path].Staged {
				id, err = diskID(root, f.Path)
				if err != nil {
					return nil, err
				}
			}
			f.HasStage = s.drafts[f.Path].Staged
			f.State, err = s.state(f.Path, id)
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

func (r *Repo) FolderFiles(dir string) ([]WorkFile, error) {
	if dir == "" || !safePath(dir) {
		return nil, errors.New("choose a repository folder")
	}
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s, err := r.snapshot()
	if err != nil {
		return nil, err
	}
	var files []WorkFile
	queue := []string{dir}
	for len(queue) > 0 {
		dir = queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		rows, err := s.browse(root, dir)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.Directory {
				queue = append(queue, row.Path)
			} else {
				files = append(files, row)
			}
		}
	}
	return files, nil
}

func (f WorkFile) Actions() []string {
	var actions []string
	switch f.State {
	case Unstaged:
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

// Capture the staged bytes. An edit after staging belongs to the next review.
func (r *Repo) capture(root *os.Root, p string) ([]byte, error) {
	f, err := root.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, blob := FileType(p); blob {
		data, err := encodeBlob(r.blocks, p, f)
		if err != nil {
			return nil, err
		}
		n, _, err := parseNode(p, data)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(filepath.Join(r.store, "files", n.SHA256)); os.IsNotExist(err) {
			err = r.assembleLocal(n)
			return data, err
		} else {
			return data, err
		}
	}
	b, err := readLimit(f, noteLimit)
	if err != nil {
		return nil, err
	}
	if _, is, err := parseNode(p, b); is || err != nil {
		return nil, fmt.Errorf("%s must contain UTF-8 text", p)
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
	if err := r.reconcile(); err != nil {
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
			want, err := contentID(p, b)
			if err != nil {
				return err
			}
			if want == id || s.previous[p] == id && id != "" {
				return nil
			}
		}
		b, err := r.capture(root, p)
		if err != nil {
			return err
		}
		captured, err := contentID(p, b)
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
	for p := range s.entries {
		if !seen[p] && s.previous[p] != "" {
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
		r.event("done", fmt.Sprintf("Staged %d file changes", len(next)))
	}
	return err
}

func (r *Repo) writeEntry(root *os.Root, p string, b []byte, expected string) error {
	n, blob, err := parseNode(p, b)
	if err != nil {
		return err
	}
	var src io.Reader = bytes.NewReader(b)
	if blob {
		f, err := os.Open(filepath.Join(r.store, "files", n.SHA256))
		if err != nil {
			return err
		}
		defer f.Close()
		src = f
	}
	if err = root.MkdirAll(path.Dir(p), 0755); err != nil {
		return err
	}
	tmp := ".muh-disk/write-" + RandomID()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = io.Copy(f, src)
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err != nil {
		return err
	}
	if ce != nil {
		return ce
	}
	now, err := diskID(root, p)
	if err != nil {
		return err
	}
	if now != expected {
		return fmt.Errorf("%s changed during checkout", p)
	}
	return root.Rename(tmp, p)
}

func (r *Repo) FileAction(p, action string) error {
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
	case action == "Add" && state == Unstaged && id != "":
		d.Data, err = r.capture(root, p)
	case action == "Remove" && state == Present:
		d.Remove = true
	case action == "Restore" && state == Removed && tracked:

		keep = false
	case action == "Unstage" && (s.drafts[p].Staged && !s.drafts[p].Remove):
		keep = false
	case action == "Delete" && (state == Removed || state == Unstaged):

		d.Remove = true
		keep = tracked
	default:
		return fmt.Errorf("%s is unavailable for %s", action, state)
	}
	if err != nil {
		return err
	}
	err = r.saveReview(s.head, func(m map[string]Draft) error {
		// Check HEAD before applying an action to the user's file.
		switch {
		case action == "Restore" && id == "":
			if err := r.writeEntry(root, p, b, ""); err != nil {
				return err
			}
		case action == "Delete" && id != "":
			now, err := diskID(root, p)
			if err != nil {
				return err
			}
			if now != id {
				return fmt.Errorf("%s changed before deletion", p)
			}
			if err := root.Remove(p); err != nil {
				return err
			}
		}
		if keep {
			m[p] = d
		} else {
			delete(m, p)
		}
		return nil
	})
	if err == nil {
		r.event("info", action+" · "+p)
	}
	return err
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
				r.event("error", "Update shared folder: "+err.Error())
			}
		}
	}
}

func (r *Repo) checkoutFiles() error {
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	return r.reconcile()
}

func (r *Repo) reconcile() error {
	s, err := r.snapshot()
	if err != nil {
		return err
	}
	r.mu.Lock()
	ready := s.head != "" && r.target == s.head
	r.mu.Unlock()
	if !ready {
		return nil
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	baseline := s.previous
	if err = recordStaged(baseline, s.entries, s.drafts); err != nil {
		return err
	}
	changed := false
	for p, old := range baseline {
		if _, ok := s.entries[p]; ok {
			continue
		}
		current, err := diskID(root, p)
		if err != nil && !errors.Is(err, errFileType) {
			return err
		}
		if err == nil && current == old {
			if err = root.Remove(p); err != nil {
				return err
			}
			for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
				if root.Remove(dir) != nil {
					break
				}
			}
		}
		delete(baseline, p)
		changed = true
	}
	for p, b := range s.entries {
		if !safePath(p) {
			return fmt.Errorf("invalid path %q", p)
		}
		want, err := contentID(p, b)
		if err != nil {
			return err
		}
		old := baseline[p]
		if n, blob, _ := parseNode(p, b); blob && old != want {
			if _, err := os.Stat(filepath.Join(r.store, "files", n.SHA256)); os.IsNotExist(err) {
				continue
			} else if err != nil {
				return err
			}
		}
		if old == want {
			continue
		}
		current, err := diskID(root, p)
		if errors.Is(err, errFileType) {
			r.event("waiting", "Kept local file type · "+p)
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
			r.event("waiting", "Kept local change · "+p)
		}
		baseline[p] = want
		changed = true
	}
	if changed {
		if err = writeJSON(filepath.Join(r.Root, "checkout.json"), baseline); err != nil {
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
	for _, j := range r.jobs {
		if j.State != "Complete" {
			return nil
		}
	}
	old, err := r.db.Ref(gitdb.Checkpoint)
	if err != nil || old == head {
		return err
	}
	if err = r.db.SetRef(gitdb.Checkpoint, head); err == nil {
		r.checkpoint.Store(&head)
		r.revision.Add(1)
		r.event("done", "Updated shared folder")
	}
	return err
}
