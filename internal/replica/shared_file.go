package replica

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

// Only our narrowly reserved sibling names are hidden. An owner's photo.jpg.tmp
// is an ordinary repository file.
func transferTempName(name string) bool {
	token, ok := strings.CutPrefix(strings.ToLower(name), ".muh-disk-")
	if !ok {
		return false
	}
	token, ok = strings.CutSuffix(token, ".tmp")
	return ok && len(token) == 24 && strings.Trim(token, "0123456789abcdef") == ""
}

type siblingTemp struct {
	dir  *os.Root
	f    *os.File
	name string
	info os.FileInfo
}

// Names contain a random 96-bit nonce. Keep the reservation through cleanup,
// including while a worker has been cancelled and is still unwinding.
var siblingTemps = struct {
	sync.Mutex
	active map[*siblingTemp]bool
}{active: make(map[*siblingTemp]bool)}

func createSibling(root *os.Root, p string) (*siblingTemp, error) {
	if !safePath(p) {
		return nil, fmt.Errorf("invalid repository path %q", p)
	}
	siblingTemps.Lock()
	defer siblingTemps.Unlock()
	parent := path.Dir(p)
	if err := root.MkdirAll(parent, 0755); err != nil {
		return nil, err
	}
	dir, err := root.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	name := ".muh-disk-" + RandomID() + ".tmp"
	f, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		dir.Close()
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		dir.Remove(name)
		dir.Close()
		return nil, err
	}
	tmp := &siblingTemp{dir, f, name, st}
	siblingTemps.active[tmp] = true
	return tmp, nil
}

func (t *siblingTemp) close() {
	siblingTemps.Lock()
	defer siblingTemps.Unlock()
	t.f.Close()
	if st, err := t.dir.Lstat(t.name); err == nil && os.SameFile(st, t.info) {
		t.dir.Remove(t.name)
	}
	t.dir.Close()
	delete(siblingTemps.active, t)
}

func syncDirectory(dir *os.Root) error {
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Publish only into the directory in which we created this temporary file.
// Compare the previous bytes and file identity immediately before replacement.
func (t *siblingTemp) install(root *os.Root, p, expected string) error {
	parent, err := root.Stat(path.Dir(p))
	if err != nil {
		return err
	}
	opened, err := t.dir.Stat(".")
	if err != nil || !os.SameFile(parent, opened) {
		return fmt.Errorf("%s: destination directory changed", p)
	}
	st, err := t.dir.Lstat(t.name)
	if err != nil || !os.SameFile(st, t.info) {
		return fmt.Errorf("%s: transfer temporary file changed", p)
	}
	base := path.Base(p)
	if expected == "" {
		if err := publishSharedFile(t.dir, t.name, base); err != nil {
			return err
		}
	} else {
		// Keep the old file at its ordinary pathname while checking it. A
		// process death before rename therefore leaves the old tree intact.
		old, err := t.dir.Lstat(base)
		if err != nil || !old.Mode().IsRegular() {
			return fmt.Errorf("%s: %w", p, errCheckoutChanged)
		}
		f, err := t.dir.Open(base)
		if err != nil {
			return err
		}
		hash, _, err := fileDigest(f)
		after, statErr := f.Stat()
		f.Close()
		if err != nil {
			return err
		}
		now, err := t.dir.Lstat(base)
		if statErr != nil || err != nil || hash != expected || !os.SameFile(old, after) ||
			!os.SameFile(after, now) || old.Size() != after.Size() || !old.ModTime().Equal(after.ModTime()) ||
			after.Size() != now.Size() || !after.ModTime().Equal(now.ModTime()) {
			return fmt.Errorf("%s: %w", p, errCheckoutChanged)
		}
		if err := t.dir.Rename(t.name, base); err != nil {
			return err
		}
	}
	return syncDirectory(t.dir)
}

func sameRegularFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && a.Mode().IsRegular() && b.Mode().IsRegular() &&
		os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && sameFileChangeTime(a, b)
}

func matchesFile(f *os.File, n Node) bool {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != n.Size {
		return false
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false
	}
	h, size, err := fileDigest(f)
	if err != nil || size != n.Size || h != n.SHA256 {
		return false
	}
	_, err = f.Seek(0, io.SeekStart)
	return err == nil
}

func (r *Repo) blobFile(root *os.Root, p string, n Node) (*os.File, error) {
	paths := append([]string{p}, r.index.otherPaths(p, n.Manifest)...)
	for _, name := range paths {
		f, err := openRegular(root, name)
		if err == nil {
			if matchesFile(f, n) {
				return f, nil
			}
			f.Close()
		}
	}
	for _, store := range r.oldStores() {
		f, err := os.Open(filepath.Join(store, "files", n.SHA256))
		if err == nil {
			if matchesFile(f, n) {
				return f, nil
			}
			f.Close()
		}
	}
	return nil, fmt.Errorf("%s: missing blob with SHA-256 %s", p, n.SHA256)
}

func (r *Repo) copyShared(root *os.Root, p string, n Node, out io.Writer, ctx context.Context, peers []Peer, progress func(int64)) ([]byte, error) {
	// Old repositories can have the verified whole file but no raw blocks.
	// Import its metadata while copying. New downloads normally use IPFS.
	if f, err := r.blobFile(root, p, n); err == nil {
		defer f.Close()
		desc, raw, err := r.describeBlob(p, io.TeeReader(f, out), "")
		if err != nil {
			return nil, err
		}
		if desc != n {
			return nil, errors.New("source blob changed or has a different manifest")
		}
		progress(n.Size)
		return raw, nil
	}
	raw, err := r.streamBlob(ctx, n, peers, out, progress)
	if errors.Is(err, errMissingBlock) {
		return nil, fmt.Errorf("Missing %s (SHA-256 %s): %w", p, n.SHA256, err)
	}
	return raw, err
}

func (r *Repo) writeEntry(root *os.Root, p string, b []byte, expected string) error {
	entry, err := r.prepareEntry(r.ctx, root, p, b, nil)
	if err != nil {
		return err
	}
	defer entry.tmp.close()
	return entry.install(r, root, p, expected)
}

type preparedEntry struct {
	tmp  *siblingTemp
	node Node
	blob bool
	raw  []byte
}

func (r *Repo) prepareEntry(ctx context.Context, root *os.Root, p string, b []byte, peers []Peer) (*preparedEntry, error) {
	n, blob, err := r.parseNode(p, b)
	if err != nil {
		return nil, err
	}
	tmp, err := createSibling(root, p)
	if err != nil {
		return nil, err
	}
	prepared := &preparedEntry{tmp: tmp, node: n, blob: blob}
	if blob {
		if ctx == nil {
			ctx = context.Background()
		}
		prepared.raw, err = r.copyShared(root, p, n, tmp.f, ctx, peers, func(int64) {})
		if err == nil && !matchesFile(tmp.f, n) {
			err = fmt.Errorf("%s: temporary file verification failed", p)
		}
	} else {
		_, err = tmp.f.Write(b)
	}
	if err == nil {
		err = tmp.f.Sync()
	}
	if err != nil {
		tmp.close()
		return nil, err
	}
	return prepared, nil
}

func (entry *preparedEntry) install(r *Repo, root *os.Root, p, expected string) error {
	if entry.blob {
		if err := r.index.forgetResidence(p, entry.node.SHA256); err != nil {
			return err
		}
	}
	if err := entry.tmp.install(root, p, expected); err != nil {
		return err
	}
	if entry.blob {
		return r.recordVerified(root, p, entry.node, entry.raw)
	}
	return nil
}

func linkAndRemove(dir *os.Root, from, to string) error {
	if err := dir.Link(from, to); err != nil {
		return err
	}
	return dir.Remove(from)
}

func (r *Repo) readShared(root *os.Root, p string, n Node, w io.Writer) error {
	f, missing := r.blobFile(root, p, n)
	if missing == nil {
		defer f.Close()
		if w == io.Discard {
			return nil
		}
		h := sha256.New()
		size, err := io.Copy(io.MultiWriter(w, h), f)
		if err == nil && (size != n.Size || hex.EncodeToString(h.Sum(nil)) != n.SHA256) {
			return fmt.Errorf("%s changed during read", p)
		}
		return err
	}
	// The bytes may still exist in duplicate files' verified ranges or old
	// block caches. Discover missing content before starting an export.
	if _, err := r.streamBlob(r.ctx, n, nil, io.Discard, func(int64) {}); err != nil {
		return missing
	}
	if w == io.Discard {
		return nil
	}
	_, err := r.streamBlob(r.ctx, n, nil, w, func(int64) {})
	return err
}

func (r *Repo) addShared(p string, src io.Reader) error {
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	previous, err := diskID(root, p)
	if err != nil {
		return err
	}
	tmp, err := createSibling(root, p)
	if err != nil {
		return err
	}
	defer tmp.close()
	var data []byte
	var n Node
	var raw []byte
	_, blob := r.FileType(p)
	if blob {
		n, raw, err = r.describeBlob(p, io.TeeReader(src, tmp.f), "")
		if err == nil {
			data, err = marshalNode(n)
		}
	} else {
		data, err = readLimit(io.TeeReader(src, tmp.f), noteLimit)
		if err == nil {
			_, _, err = r.parseNode(p, data)
		}
	}
	if err != nil {
		return err
	}
	id, err := r.contentID(p, data)
	if err != nil {
		return err
	}
	if previous != id {
		baseline, err := r.checkoutBaseline()
		if err != nil {
			return err
		}
		if previous != "" && previous != checkedOutHash(baseline[p]) {
			return fmt.Errorf("%s contains a local change", p)
		}
		if err := tmp.f.Sync(); err != nil {
			return err
		}
		if blob {
			if err := r.index.forgetResidence(p, n.SHA256); err != nil {
				return err
			}
		}
		if err := tmp.install(root, p, previous); err != nil {
			return err
		}
	}
	if blob {
		if err := r.recordVerified(root, p, n, raw); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.updateDrafts(func(m map[string]Draft) error {
		m[p] = Draft{Data: data}
		return nil
	})
}

var errCheckoutChanged = errors.New("destination changed during checkout")

// Recover locators on a fresh install and for preview 4 working files. The
// usual app restart needs only the already saved metadata.
func (r *Repo) indexVisible(root *os.Root, p string, n Node) error {
	if r.index.residentSince(p, n) != 0 {
		return nil
	}
	if raw, err := r.localBlock(n.Manifest, manifestLimit); err == nil {
		return r.recordVerified(root, p, n, raw)
	}
	f, err := openRegular(root, p)
	if err != nil {
		return err
	}
	defer f.Close()
	current, raw, err := r.describeBlob(p, f, "")
	if err != nil {
		return err
	}
	if current != n {
		return fmt.Errorf("%s: %w", p, errCheckoutChanged)
	}
	return r.recordVerified(root, p, n, raw)
}

func (r *Repo) reconcileBlob(root *os.Root, p string, n Node, head, checkpoint, previous string) (bool, error) {
	if head == checkpoint && previous == n.SHA256 && r.index.residentSince(p, n) != 0 {
		return true, nil
	}
	current, err := diskID(root, p)
	if err != nil && !errors.Is(err, errFileType) {
		return false, err
	}
	if err == nil && current == n.SHA256 {
		st, err := root.Stat(p)
		if err != nil {
			return false, err
		}
		if st.Size() != n.Size {
			return false, errors.New("blob size differs from Git entry: " + p)
		}
		if err := r.indexVisible(root, p, n); err != nil {
			return false, err
		}
		r.mu.Lock()
		if j := r.jobs[p]; j != nil && j.n == n && j.State != "Complete" {
			if j.cancel != nil {
				j.cancel()
			}
			j.run++
			j.State, j.Error, j.Done = "Complete", "", n.Size
		}
		r.mu.Unlock()
		return true, nil
	}
	if err := r.index.forgetResidence(p, n.SHA256); err != nil {
		return false, err
	}
	var conflict string
	if err != nil || current != previous || previous == n.SHA256 {
		conflict = fmt.Sprintf("Missing %s (SHA-256 %s). Kept local change", p, n.SHA256)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if *r.registryHead.Load() != head || r.target != head || r.ctx.Err() != nil {
		return false, nil
	}
	j := r.jobs[p]
	if j == nil || j.n != n {
		if j != nil && j.cancel != nil {
			j.cancel()
		}
		j = &task{Transfer: Transfer{Path: p, Size: n.Size}, n: n}
		r.jobs[p] = j
	}
	if conflict != "" {
		if j.State != "Failed" || j.Error != conflict {
			if j.cancel != nil {
				j.cancel()
			}
			j.run++
			j.State, j.Error = "Failed", conflict
			r.event("warning", conflict)
		}
	} else if j.State == "" || j.State == "Complete" {
		r.startLocked(j)
	}
	return false, nil
}

func (r *Repo) receiveShared(ctx context.Context, j *task, peers []Peer, progress func(int64)) error {
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	baseline, err := r.checkoutBaseline()
	if err != nil {
		return err
	}
	expected := checkedOutHash(baseline[j.Path])
	current, err := diskID(root, j.Path)
	if err != nil {
		return err
	}
	if current == j.n.SHA256 {
		return r.indexVisible(root, j.Path, j.n)
	}
	if current != expected || expected == j.n.SHA256 {
		return fmt.Errorf("%s: %w", j.Path, errCheckoutChanged)
	}
	tmp, err := createSibling(root, j.Path)
	if err != nil {
		return err
	}
	defer tmp.close()
	raw, err := r.copyShared(root, j.Path, j.n, tmp.f, ctx, peers, progress)
	if err != nil {
		return err
	}
	if err := tmp.f.Sync(); err != nil {
		return err
	}
	if !matchesFile(tmp.f, j.n) {
		return fmt.Errorf("%s: temporary file verification failed", j.Path)
	}
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	r.mu.Lock()
	if err := ctx.Err(); err != nil {
		r.mu.Unlock()
		return err
	}
	if r.jobs[j.Path] != j || r.target != *r.registryHead.Load() {
		r.mu.Unlock()
		return fmt.Errorf("%s: transfer target changed", j.Path)
	}
	if err = r.index.forgetResidence(j.Path, j.n.SHA256); err == nil {
		err = tmp.install(root, j.Path, expected)
	}
	r.mu.Unlock()
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s: %w", j.Path, errCheckoutChanged)
		}
		return err
	}
	// Recording residence can verify a second on-device copy of this blob.
	return r.recordVerified(root, j.Path, j.n, raw)
}
