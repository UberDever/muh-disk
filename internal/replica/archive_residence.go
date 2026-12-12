package replica

import (
	"context"
	"io"
	"os"
	"time"
)

// The caller has verified the bytes at p. A second path may inherit their
// residence only while the older copy still exists and verifies on this device.
func (r *Repo) recordVerified(root *os.Root, p string, n Node, raw []byte) error {
	if r.index.residentSince(p, n) != 0 {
		return nil
	}
	ctx := r.ctx
	if ctx == nil { // Private review restoration runs during the first open.
		ctx = context.Background()
	}
	since := time.Now().Unix()
	for _, other := range r.index.otherPaths(p, n.Manifest) {
		age := r.index.residentSince(other, n)
		if age == 0 || age >= since {
			continue
		}
		if _, err := verifyArchiveFile(ctx, root, other, n, io.Discard, false); err == nil && r.index.residentSince(other, n) == age {
			since = age
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.index.record(p, n, raw, since); err != nil {
		return err
	}
	r.event("detail", "Recorded first verified local presence · "+p)
	return nil
}
