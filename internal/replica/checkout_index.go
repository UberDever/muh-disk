package replica

import (
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

// Cache parsed identities, never file bodies. treeMu protects this map.
// An object ID alone cannot prove that the local file survived an edit.
type verifiedEntry struct {
	oid   gitdb.ObjectID
	hash  string
	node  *Node
	stamp os.FileInfo
}

type digestFile func(*os.File) (string, int64, error)

// Keep the reader and counters local to one checkout, including retries.
type checkoutPass struct {
	digest                             digestFile
	gitRead, gitReused, hashed, reused int
	gitBytes, hashedBytes              int64
}

// Keep all names for removal detection. Read changed Git objects and paths
// requiring recovery. Never infer absence from a diff against an older tip.
func (r *Repo) checkoutSnapshot(stats *checkoutPass, report func(int, int)) (s treeSnapshot, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s.head, err = r.db.Ref("HEAD")
	if err != nil || s.head == "" || s.head != r.target {
		s.head = ""
		return
	}
	if err = r.localSnapshotLocked(&s); err != nil {
		return
	}
	s.previous = maps.Clone(s.previous)
	next := make(map[string]verifiedEntry, len(r.checked))
	s.entries = make(map[string][]byte, len(s.previous))
	err = r.db.Walk(s.head, report, func(p string, oid gitdb.ObjectID, read func() ([]byte, error)) error {
		if !safePath(p) {
			return fmt.Errorf("invalid path %q", p)
		}
		prev := s.previous[p]
		if v, ok := r.checked[p]; ok && v.oid == oid && !s.drafts[p].Staged && v.hash == prev {
			stats.gitReused++
			next[p] = v
			s.entries[p] = nil
			return nil
		}
		b, e := read()
		if e != nil {
			return e
		}
		stats.gitRead++
		stats.gitBytes += int64(len(b))
		n, blob, e := r.parseNode(p, b)
		if e != nil {
			return e
		}
		v := verifiedEntry{oid: oid}
		if blob {
			v.node = &n
			v.hash = n.SHA256
		} else {
			v.hash = digest(b)
		}
		next[p] = v
		if !s.drafts[p].Staged && (blob || v.hash == prev) {
			b = nil
		}
		s.entries[p] = b
		return nil
	})
	if err == nil {
		r.checked = next
	}
	return
}

// Keep the expensive formatting off the normal verification path.
func fileChanges(a, b os.FileInfo) string {
	var changes []string
	if !os.SameFile(a, b) {
		changes = append(changes, fileIdentityChange(a, b))
	}
	if a.Mode().Type() != b.Mode().Type() {
		changes = append(changes, fmt.Sprintf("type %s → %s", a.Mode().Type(), b.Mode().Type()))
	}
	if a.Size() != b.Size() {
		changes = append(changes, fmt.Sprintf("size %d → %d", a.Size(), b.Size()))
	}
	if !a.ModTime().Equal(b.ModTime()) {
		changes = append(changes, fmt.Sprintf("mtime ns %d → %d", a.ModTime().UnixNano(), b.ModTime().UnixNano()))
	}
	if !sameFileChangeTime(a, b) {
		changes = append(changes, fmt.Sprintf("ctime ns %d → %d", fileChangeTime(a), fileChangeTime(b)))
	}
	return strings.Join(changes, ", ")
}

type localRead struct {
	before, after, current os.FileInfo
	hash                   string
	size                   int64
	cached                 bool
}

func (pass *checkoutPass) readLocal(root *os.Root, p string, n Node, stamp os.FileInfo) (v localRead, err error) {
	f, err := openRegular(root, p)
	if err != nil {
		return v, err
	}
	defer f.Close()
	v.before, err = f.Stat()
	if err != nil {
		return v, err
	}
	if sameRegularFile(stamp, v.before) {
		pass.reused++
		v.cached = true
		v.hash, v.size, v.after = n.SHA256, n.Size, v.before
	} else {
		v.hash, v.size, err = pass.digest(f)
		if err != nil {
			return v, err
		}
		pass.hashed++
		pass.hashedBytes += v.size
		v.after, err = f.Stat()
		if err != nil {
			return v, err
		}
	}
	// A rename can leave the descriptor unchanged. Reuse checkout's
	// post-read size check to verify the directory entry as well.
	v.current, err = root.Lstat(p)
	if err != nil {
		return v, fmt.Errorf("%s: %w · local path after read: %w", p, errCheckoutChanged, err)
	}
	return v, nil
}

func (v localRead) changes() string {
	var details []string
	if !sameRegularFile(v.before, v.after) {
		details = append(details, "during read · "+fileChanges(v.before, v.after))
	}
	if !sameRegularFile(v.after, v.current) {
		details = append(details, "at path · "+fileChanges(v.after, v.current))
	}
	return strings.Join(details, " · ")
}

func (v localRead) timestampsOnly(n Node) bool {
	return v.hash == n.SHA256 && v.size == n.Size && v.current.Mode().IsRegular() &&
		v.before.Size() == n.Size && v.after.Size() == n.Size && v.current.Size() == n.Size &&
		os.SameFile(v.before, v.after) && os.SameFile(v.after, v.current)
}

func (r *Repo) checkoutDigest(root *os.Root, p string, n Node, pass *checkoutPass) (string, time.Time, error) {
	entry := r.checked[p]
	v, err := pass.readLocal(root, p, n, entry.stamp)
	if err != nil {
		if v.before == nil && os.IsNotExist(err) {
			return "", time.Time{}, nil
		}
		return "", time.Time{}, err
	}
	if change := v.changes(); change != "" {
		entry.stamp = nil
		r.checked[p] = entry
		if !v.timestampsOnly(n) {
			return "", time.Time{}, fmt.Errorf("%s: %w · local file %s", p, errCheckoutChanged, change)
		}
		// One retry, from a fresh descriptor, without using a cached digest.
		r.event("detail", fmt.Sprintf("Local checkout · %s · %s · reopening to verify SHA-256", p, change))
		prior := v.current
		v, err = pass.readLocal(root, p, n, nil)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("%s: %w · local retry: %w", p, errCheckoutChanged, err)
		}
		if !os.SameFile(prior, v.before) {
			return "", time.Time{}, fmt.Errorf("%s: %w · local file replaced on retry · %s", p, errCheckoutChanged, fileChanges(prior, v.before))
		}
		if change := v.changes(); change != "" {
			return "", time.Time{}, fmt.Errorf("%s: %w · local retry %s", p, errCheckoutChanged, change)
		}
		if v.hash != n.SHA256 || v.size != n.Size || v.current.Size() != v.size {
			return "", time.Time{}, fmt.Errorf("%s: %w · local retry differs from Git · SHA-256 %s, expected %s · size %d, expected %d", p, errCheckoutChanged, v.hash, n.SHA256, v.size, n.Size)
		}
		r.event("detail", "Local checkout · "+p+" · SHA-256 and size verified on retry")
	}
	if v.size != v.current.Size() || v.hash == n.SHA256 && v.size != n.Size {
		return "", time.Time{}, fmt.Errorf("%s: %w · read %d bytes, local size %d, Git size %d", p, errCheckoutChanged, v.size, v.current.Size(), n.Size)
	}
	if v.hash == n.SHA256 && !v.cached {
		entry.stamp = v.current
		r.checked[p] = entry
	}
	return v.hash, v.current.ModTime(), nil
}
