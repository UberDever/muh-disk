package replica

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckoutChangeTimeOnly(t *testing.T) {
	r, p := pendingLocalPhoto(t)
	var reads int
	err := r.reconcile(func(f *os.File) (string, int64, error) {
		reads++
		hash, n, err := fileDigest(f)
		if reads == 1 {
			// chmod alters ctime without changing the bytes or mtime.
			time.Sleep(10 * time.Millisecond)
			must(t, os.Chmod(filepath.Join(r.Folder, p), 0600))
		}
		return hash, n, err
	})
	must(t, err)
	if h, o := r.Heads(); h == "" || h != o || reads != 2 {
		t.Fatalf("head=%q old=%q reads=%d", h, o, reads)
	}
	for _, e := range r.log.Events(r.Root, 64) {
		if strings.Contains(e.Message, "ctime ns") && !strings.Contains(e.Message, "mtime ns") {
			return
		}
	}
	t.Fatal("missing ctime diagnostic")
}

// A new inode is a replacement even if both reads match the Git hash.
func TestCheckoutRefusesReplacementBetweenReads(t *testing.T) {
	r, p := pendingLocalPhoto(t)
	path := filepath.Join(r.Folder, p)
	other := filepath.Join(r.Folder, "other.jpg")
	must(t, os.WriteFile(other, []byte("photo"), 0600))
	r.log.SetNotify(func() {
		events := r.log.Events(r.Root, 1)
		if len(events) > 0 && strings.Contains(events[0].Message, "reopening to verify") {
			must(t, os.Rename(other, path))
		}
	})
	defer r.log.SetNotify(nil)
	err := r.reconcile(func(f *os.File) (string, int64, error) {
		hash, n, err := fileDigest(f)
		ts := time.Unix(12345, 0)
		must(t, os.Chtimes(path, ts, ts))
		return hash, n, err
	})
	if err == nil || !strings.Contains(err.Error(), "replaced on retry · device/inode") {
		t.Fatal(err)
	}
	if _, old := r.Heads(); old != "" || r.checked[p].stamp != nil {
		t.Fatal("cached or accepted a replacement")
	}
}
