package disk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/UberDever/muh-disk/blob"
)

type Payload struct {
	Path, Hash string
	Size       int64
}
type Change struct{ Kind, Path string }
type inventory struct{ local, known, deleted, markers map[string]bool }

const deletedDir = ".muh-disk/deleted/"

func split0(data []byte) []string {
	return strings.FieldsFunc(string(data), func(c rune) bool { return c == 0 })
}
func logicalPath(path string) (string, bool) {
	if strings.HasPrefix(path, pointerDir) {
		return strings.TrimPrefix(path, pointerDir), true
	}
	return path, false
}
func (r *Repo) Payload(path string) (Payload, error) {
	if !safePath(path) {
		return Payload{}, fmt.Errorf("invalid payload path %q", path)
	}
	b, err := r.git("show", "HEAD:"+pointerDir+path)
	if err != nil {
		return Payload{}, err
	}
	return parsePayload(path, b)
}
func parsePayload(path string, b []byte) (Payload, error) {
	f, err := decode(b)
	if err != nil || len(f) != 4 || f[0] != "sha256" || f[2] != "size" || !bytes.HasPrefix(b, []byte("b(")) {
		return Payload{}, fmt.Errorf("invalid pointer for %q", path)
	}
	digest, e := hex.DecodeString(f[1])
	n, nErr := strconv.ParseInt(f[3], 10, 64)
	if e != nil || len(digest) != sha256.Size || nErr != nil || n < 0 {
		return Payload{}, fmt.Errorf("invalid digest or size for %q", path)
	}
	return Payload{path, f[1], n}, nil
}
func (r *Repo) Payloads() ([]Payload, error) {
	revision, err := r.headRevision()
	if err != nil {
		return nil, err
	}
	return r.payloadsAt(revision)
}

func (r *Repo) payloadsAt(revision string) ([]Payload, error) {
	if revision == "" {
		return nil, nil
	}
	// Use object IDs from a single tree. The batch protocol then works with
	// arbitrary filenames (including newlines) and reads this exact revision.
	raw, err := r.git("ls-tree", "-r", "-z", revision, "--", strings.TrimSuffix(pointerDir, "/"))
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var paths []string
	var ids strings.Builder
	for _, entry := range split0(raw) {
		header, name, ok := strings.Cut(entry, "\t")
		path, pointer := logicalPath(name)
		fields := strings.Fields(header)
		if !ok || !pointer || !safePath(path) || len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("unexpected metadata entry %q", entry)
		}
		paths = append(paths, path)
		ids.WriteString(fields[2] + "\n")
	}
	objects, err := r.gitWithInput(nil, []byte(ids.String()), "cat-file", "--batch=%(objectsize)")
	if err != nil {
		return nil, err
	}
	out := make([]Payload, 0, len(paths))
	for _, path := range paths {
		header, rest, ok := bytes.Cut(objects, []byte("\n"))
		n, err := strconv.Atoi(string(header))
		if !ok || err != nil || n < 0 || n >= len(rest) || rest[n] != '\n' {
			return nil, fmt.Errorf("invalid Git object length for %q", path)
		}
		obj, err := parsePayload(path, rest[:n])
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
		objects = rest[n+1:]
	}
	return out, nil
}
func (r *Repo) scan(revision string) (inventory, error) {
	s := inventory{map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}}
	if revision != "" {
		raw, err := r.git("ls-tree", "-r", "-z", "--name-only", revision)
		if err != nil {
			return s, err
		}
		for _, p := range split0(raw) {
			if strings.HasPrefix(p, deletedDir) {
				record, err := r.git("show", revision+":"+p)
				if err != nil {
					return s, err
				}
				fields, err := decode(record)
				if err != nil || len(fields) != 1 || !safePath(fields[0]) || p != deletedDir+recordName(fields[0]) {
					return s, fmt.Errorf("invalid deletion record %q", p)
				}
				s.markers[fields[0]], s.deleted[fields[0]] = true, true
				continue
			}
			path, pointer := logicalPath(p)
			if !safePath(path) {
				return s, fmt.Errorf("reserved path in repository: %q", p)
			}
			if _, dup := s.known[path]; dup {
				return s, fmt.Errorf("both Git file and blob pointer exist for %q; resolve with Git", path)
			}
			s.known[path] = pointer
		}
		// Git's name-only -z output with an empty tformat inserts empty records.
		raw, err = r.git("log", "--format=tformat:", "-z", "--no-renames", "--diff-filter=D", "--name-only", revision)
		if err != nil {
			return s, err
		}
		for _, entry := range split0(raw) {
			p, _ := logicalPath(entry)
			s.deleted[p] = true
		}
	}
	raw, err := r.git("ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return s, err
	}
	paths := split0(raw)
	for p := range s.known {
		paths = append(paths, p)
	}
	for _, p := range paths {
		if !safePath(p) {
			continue
		}
		if _, seen := s.local[p]; seen {
			continue
		}
		if err := checkParents(r.Root, p); err != nil {
			return s, err
		}
		st, e := os.Lstat(filepath.Join(r.Root, p))
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return s, e
		}
		if !st.Mode().IsRegular() {
			return s, fmt.Errorf("unsupported entry %q; move it or add an ignore rule (regular files only)", p)
		}
		s.local[p] = true
	}
	return s, nil
}
func (s inventory) changes() []Change {
	var out []Change
	for p := range s.known {
		if !s.local[p] {
			out = append(out, Change{"missing", p})
		}
	}
	for p := range s.local {
		if _, ok := s.known[p]; !ok && s.deleted[p] {
			out = append(out, Change{"restore", p})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
func (r *Repo) Changes(integrate bool) ([]Change, error) {
	done, err := lock(r.State, "metadata.lock", true)
	if err != nil {
		return nil, err
	}
	defer done()
	if integrate {
		if _, err = r.integrate(); err != nil {
			return nil, err
		}
	}
	revision, err := r.headRevision()
	if err != nil {
		return nil, err
	}
	s, err := r.scan(revision)
	if err != nil {
		return nil, err
	}
	return s.changes(), nil
}
func (r *Repo) isBlob(f *os.File, path string) (bool, error) {
	typ := mime.TypeByExtension(filepath.Ext(path))
	if typ == "" {
		var header [512]byte
		n, err := f.Read(header[:])
		if err != nil && err != io.EOF {
			return false, err
		}
		typ = http.DetectContentType(header[:n])
		if _, err = f.Seek(0, 0); err != nil {
			return false, err
		}
	}
	typ, _, _ = strings.Cut(typ, ";")
	for _, rule := range strings.Split(r.MIME, ",") {
		if rule == typ || strings.HasSuffix(rule, "/*") && strings.HasPrefix(typ, strings.TrimSuffix(rule, "*")) {
			return true, nil
		}
	}
	return false, nil
}
func (r *Repo) snapshot(f *os.File, path string, wasBlob, stage bool) (Payload, []byte, error) {
	read := func(src io.Reader) (Payload, []byte, error) {
		ptr, err := blob.Pointer(src)
		if err != nil {
			return Payload{}, nil, err
		}
		raw := []byte(ptr)
		obj, err := parsePayload(path, raw)
		return obj, raw, err
	}
	dir := filepath.Join(r.State, "stage")
	if !stage || wasBlob {
		obj, raw, err := read(f)
		if err != nil || !stage {
			return obj, raw, err
		}
		if staged, err := regular(dir, obj.Hash); err == nil {
			err = verifyTransfer(context.Background(), staged, obj)
			staged.Close()
			if err == nil {
				return obj, raw, nil
			}
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return Payload{}, nil, err
		}
	}
	if err := checkParents(r.State, "stage/object"); err != nil {
		return Payload{}, nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Payload{}, nil, err
	}
	tmp, err := os.CreateTemp(dir, ".stage-*")
	if err != nil {
		return Payload{}, nil, err
	}
	defer os.Remove(tmp.Name())
	obj, raw, err := read(io.TeeReader(f, tmp))
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, obj.Hash))
	}
	return obj, raw, err
}
func nulPaths(paths []string) []byte {
	if len(paths) == 0 {
		return nil
	}
	return []byte(strings.Join(paths, "\x00") + "\x00")
}
func (r *Repo) updateFiles(revision string, s inventory, objects []Payload, deletions, restores []string) (string, error) {
	decisions := map[string]string{}
	for _, c := range s.changes() {
		decisions[c.Path] = c.Kind
	}
	restore := map[string]bool{}
	for _, p := range restores {
		if decisions[p] != "restore" {
			return "", fmt.Errorf("%q is no longer a restore candidate", p)
		}
		restore[p] = true
	}
	for _, p := range deletions {
		if decisions[p] != "missing" {
			return "", fmt.Errorf("%q is no longer missing", p)
		}
	}
	if _, err := r.git("diff", "--cached", "--quiet"); err != nil {
		return "", errors.New("Git index has staged changes; inspect git status and commit or unstage them first")
	}
	if _, err := r.git("diff", "--quiet", "--", ".muh-disk"); err != nil {
		return "", errors.New("metadata has local edits; review with git status before committing")
	}
	committedBlobs := make(map[string]Payload, len(objects))
	for _, p := range objects {
		committedBlobs[p.Path] = p
	}
	var adds, removes []string
	metadata := map[string][]byte{}
	var baselines []Payload
	for p := range s.local {
		wasBlob, known := s.known[p]
		if !known && s.deleted[p] && !restore[p] {
			continue
		}
		f, err := regular(r.Root, p)
		if err != nil {
			return "", err
		}
		external, err := r.isBlob(f, p)
		var raw []byte
		var obj Payload
		if err == nil && (external || wasBlob) {
			obj, raw, err = r.snapshot(f, p, wasBlob, external && r.Stage)
		}
		f.Close()
		if err != nil {
			return "", err
		}
		// A MIME rule change must reconcile incoming bytes before it can stage
		// either a new pointer or an ordinary Git file.
		current, found := committedBlobs[p]
		if wasBlob != found {
			return "", fmt.Errorf("Git pointer changed while scanning %q; retry", p)
		}
		if wasBlob && obj != current {
			prior, err := r.baseline(p)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			if obj == prior {
				continue // The local bytes still await the incoming version.
			}
			if prior != current {
				return "", fmt.Errorf("both the local payload and Git pointer changed for %q; move your copy aside, receive the committed version and reconcile the files", p)
			}
		}
		if external {
			baselines = append(baselines, obj)
			metadata[pointerDir+p] = raw
			adds = append(adds, pointerDir+p)
			if known && !wasBlob {
				removes = append(removes, p)
			}
		} else {
			adds = append(adds, p)
			if wasBlob {
				removes = append(removes, pointerDir+p)
			}
		}
	}
	for _, p := range deletions {
		marker := deletedDir + recordName(p)
		adds = append(adds, marker)
		metadata[marker] = encode(p)
		if s.known[p] {
			removes = append(removes, pointerDir+p)
		} else {
			removes = append(removes, p)
		}
	}
	for _, p := range restores {
		if s.markers[p] {
			removes = append(removes, deletedDir+recordName(p))
		}
	}
	// Use an alternate index until all Git operations succeed. Readers and raw Git
	// commands see the normal index; concurrent index writers respect index.lock.
	idx, err := r.value("rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return "", err
	}
	indexLock, err := os.OpenFile(idx+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", fmt.Errorf("Git index is busy: %w", err)
	}
	indexLock.Close()
	defer os.Remove(idx + ".lock")
	if err := r.requireRevision(revision); err != nil {
		return "", err
	}
	if _, err := r.git("diff", "--cached", "--quiet"); err != nil {
		return "", errors.New("Git index changed while scanning; review staged changes and retry")
	}
	tmp, err := os.MkdirTemp(r.State, "index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	alt := filepath.Join(tmp, "index")
	env := []string{"GIT_INDEX_FILE=" + alt}
	base := revision
	if base == "" {
		base = "--empty"
	}
	if _, err = r.gitWithInput(env, nil, "read-tree", base); err != nil {
		return "", err
	}
	// Restore pointer worktree files on a failed commit so retry starts clean.
	previous := map[string][]byte{}
	committed := false
	defer func() {
		if !committed {
			for path, data := range previous {
				if data == nil {
					os.Remove(path)
				} else {
					_ = atomicFile(path, data)
				}
			}
		}
	}()
	changeMetadata := func(rel string, data []byte) error {
		if err := checkParents(r.Root, rel); err != nil {
			return err
		}
		full := filepath.Join(r.Root, rel)
		if st, e := os.Lstat(full); e == nil && !st.Mode().IsRegular() {
			return fmt.Errorf("move non-file %q before committing", rel)
		}
		old, e := os.ReadFile(full)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		if bytes.Equal(old, data) {
			return nil
		}
		if old != nil {
			if _, err := r.git("ls-files", "--error-unmatch", "--", rel); err != nil {
				return fmt.Errorf("untracked metadata at %q; move it before committing", rel)
			}
		}
		previous[full] = old
		if data == nil {
			return os.Remove(full)
		}
		return atomicFile(full, data)
	}
	for _, rel := range removes {
		if strings.HasPrefix(rel, ".muh-disk/") {
			if err = changeMetadata(rel, nil); err != nil {
				return "", err
			}
		}
	}
	for p, raw := range metadata {
		if err = changeMetadata(p, raw); err != nil {
			return "", err
		}
	}
	if len(removes) > 0 {
		if _, err = r.gitWithInput(env, nulPaths(removes), "update-index", "--force-remove", "-z", "--stdin"); err != nil {
			return "", err
		}
	}
	if len(adds) > 0 {
		if _, err = r.gitWithInput(env, nulPaths(adds), "add", "--force", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return "", err
		}
		staged, err := r.gitWithInput(env, nil, "ls-files", "--stage", "-z")
		if err != nil {
			return "", err
		}
		regularPaths := map[string]bool{}
		for _, entry := range split0(staged) {
			header, path, ok := strings.Cut(entry, "\t")
			if ok && (strings.HasPrefix(header, "100644 ") || strings.HasPrefix(header, "100755 ")) {
				regularPaths[path] = true
			}
		}
		for _, path := range adds {
			if !regularPaths[path] {
				return "", fmt.Errorf("file %q disappeared or changed type during staging; inspect it and retry", path)
			}
		}
	}
	tree, err := r.gitWithInput(env, nil, "write-tree")
	if err != nil {
		return "", err
	}
	var headTree string
	if revision != "" {
		headTree, err = r.value("rev-parse", "--verify", revision+"^{tree}")
		if err != nil {
			return "", err
		}
	}
	result := "No new changes"
	if strings.TrimSpace(string(tree)) != headTree && (revision != "" || len(adds) > 0) {
		if err := r.requireRevision(revision); err != nil {
			return "", err
		}
		out, err := r.gitWithInput(env, nil, "commit", "-m", "muh-disk: commit from "+r.Device)
		if err != nil {
			return "", err
		}
		committed = true
		if err = os.Rename(alt, idx); err != nil {
			return "", fmt.Errorf("commit created; run git reset --mixed HEAD to refresh the index: %w", err)
		}
		result = strings.TrimSpace(string(out))
	}
	committed = true
	for _, p := range baselines {
		if err := r.setBaseline(p); err != nil {
			return result, err
		}
	}
	return result, nil
}
func (r *Repo) Commit(deletions, restores []string) (string, error) {
	done, err := lock(r.State, "metadata.lock", true)
	if err != nil {
		return "", err
	}
	plan, err := r.prepare(deletions, restores)
	done()
	return r.finishSync(plan, err)
}
func (r *Repo) prepare(deletions, restores []string) (integration, error) {
	plan, err := r.integrate()
	if err != nil {
		return plan, err
	}
	before := plan.revision
	s, err := r.scan(before)
	if err != nil {
		return plan, err
	}
	payloads, err := r.payloadsAt(before)
	if err != nil {
		return plan, err
	}
	local, err := r.updateFiles(before, s, payloads, deletions, restores)
	if err != nil {
		return plan, err
	}
	plan.messages = append(plan.messages, local)
	plan.revision, err = r.headRevision()
	if err != nil {
		return plan, err
	}
	// A commit hook can alter the final tree. Validate the actual revision
	// even without a delivery peer. An unchanged revision was already read.
	if plan.revision != before {
		payloads, err = r.payloadsAt(plan.revision)
		if err != nil {
			return plan, err
		}
	}
	if len(r.Peers) != 0 {
		err = r.Queue(payloads)
	}
	return plan, err
}
