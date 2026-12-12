package replica

import (
	"fmt"
	"maps"
	"os"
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

// These counters describe one checkout. Count decoded Git payloads and
// bytes read for blob digest checks, independent of OS filesystem caches.
type checkoutStats struct {
	gitRead, gitReused, hashed, reused int
	gitBytes, hashedBytes              int64
}

// Keep all names for removal detection. Read changed Git objects and paths
// requiring recovery. Never infer absence from a diff against an older tip.
func (r *Repo) checkoutSnapshot(stats *checkoutStats, report func(int, int)) (s treeSnapshot, err error) {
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

// Reuse a digest only for the same opened, unchanged file. Take a new
// fingerprint on both sides of hashing. An interrupted read cannot seed it.
func (r *Repo) checkoutDigest(root *os.Root, p string, n Node, stats *checkoutStats) (string, time.Time, error) {
	f, err := openRegular(root, p)
	if os.IsNotExist(err) {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", time.Time{}, err
	}
	v := r.checked[p]
	if sameRegularFile(v.stamp, st) {
		stats.reused++
		return n.SHA256, st.ModTime(), nil
	}
	h, size, err := fileDigest(f)
	if err != nil {
		return "", time.Time{}, err
	}
	stats.hashed++
	stats.hashedBytes += size
	after, err := f.Stat()
	if err != nil {
		return "", time.Time{}, err
	}
	if !sameRegularFile(st, after) {
		return "", time.Time{}, fmt.Errorf("%s: %w", p, errCheckoutChanged)
	}
	if h == n.SHA256 {
		v.stamp = after
		r.checked[p] = v
	}
	return h, after.ModTime(), nil
}
