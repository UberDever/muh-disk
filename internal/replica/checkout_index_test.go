package replica

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Recreate the tablet's post-download state. The file is present and
// verified, but checkout has not yet advanced OLD_HEAD.
func pendingLocalPhoto(t *testing.T) (*Repo, string) {
	t.Helper()
	r := sharedTest(t)
	const p = "album/photo.jpg"
	putFile(t, r, p, "photo")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	r.treeMu.Lock()
	t.Cleanup(r.treeMu.Unlock)
	head, _ := r.Heads()
	r.mu.Lock()
	err := r.invalidateCheckoutLocked(head)
	r.mu.Unlock()
	must(t, err)
	r.checked = nil
	return r, p
}

func TestCheckoutReopensAfterTimestampChange(t *testing.T) {
	r, p := pendingLocalPhoto(t)
	var reads int
	var first *os.File
	err := r.reconcile(func(f *os.File) (string, int64, error) {
		reads++
		h, n, e := fileDigest(f)
		if reads == 1 {
			first = f
			ts := time.Unix(12345, 0)
			must(t, os.Chtimes(filepath.Join(r.Folder, p), ts, ts))
		} else if f == first {
			t.Fatal("retried on the old descriptor")
		}
		return h, n, e
	})
	must(t, err)
	if head, old := r.Heads(); head == "" || head != old || reads != 2 {
		t.Fatalf("head=%q old=%q reads=%d", head, old, reads)
	}
	var messages string
	for _, e := range r.log.Events(r.Root, 64) {
		messages += e.Message + "\n"
	}
	if !strings.Contains(messages, "mtime ns") || !strings.Contains(messages, "verified on retry") {
		t.Fatal(messages)
	}
	wantFile(t, r, p, "photo")
}

func TestCheckoutRejectsUnstableFiles(t *testing.T) {
	for _, tc := range []struct {
		name, detail string
		reads        int
	}{
		{"same size edit", "local retry differs from Git", 2},
		{"replacement", "at path", 1},
		{"truncation", "size 5", 1},
		{"deletion", "local path", 1},
		{"unstable time", "mtime ns", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, p := pendingLocalPhoto(t)
			path := filepath.Join(r.Folder, p)
			reads := 0
			err := r.reconcile(func(f *os.File) (string, int64, error) {
				reads++
				h, n, e := fileDigest(f)
				if reads == 1 {
					switch tc.name {
					case "same size edit":
						putFile(t, r, p, "edits")
					case "replacement":
						putFile(t, r, "other.jpg", "edits")
						must(t, os.Rename(filepath.Join(r.Folder, "other.jpg"), path))
					case "truncation":
						must(t, os.Truncate(path, 1))
					case "deletion":
						must(t, os.Remove(path))
					}
				}
				if tc.name == "unstable time" || tc.name == "same size edit" && reads == 1 {
					ts := time.Unix(int64(10000+reads), 0)
					must(t, os.Chtimes(path, ts, ts))
				}
				return h, n, e
			})
			if !errors.Is(err, errCheckoutChanged) || !strings.Contains(err.Error(), tc.detail) || reads != tc.reads {
				t.Fatalf("reads=%d err=%v", reads, err)
			}
			if head, old := r.Heads(); head == "" || old != "" || r.checked[p].stamp != nil {
				t.Fatalf("head=%q old=%q cached=%v", head, old, r.checked[p].stamp)
			}
			if tc.name == "same size edit" || tc.name == "replacement" {
				wantFile(t, r, p, "edits")
			}
		})
	}
}
