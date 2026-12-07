package catalog

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDirectoryListingReuseAndInvalidation(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "first"), nil)
	list := func(old directoryListing, now time.Time) directoryListing {
		t.Helper()
		dir, err := os.Open(root)
		check(t, err)
		defer dir.Close()
		id, err := identify(dir)
		check(t, err)
		listing, err := listWorktreeDir(dir, old, fileID{Dev: id.Dev, Ctime: now.UnixNano()})
		check(t, err)
		return listing
	}
	// Move the scan clock beyond the filesystem timestamp's race window.
	later := time.Now().Add(time.Minute)
	first := list(directoryListing{}, later)
	if first.id.Ino == 0 {
		t.Skip("filesystem lacks subsecond directory fingerprints")
	}
	reused := list(first, later)
	if &reused.entries[0] != &first.entries[0] {
		t.Fatal("did not reuse the untouched directory")
	}
	if fresh := list(first, time.Unix(0, first.id.Ctime)); fresh.id.Ino != 0 {
		t.Fatal("retained a listing in the timestamp race window")
	}
	// Preserve the old directory mtime. The directory's change timestamp
	// must still catch the addition, even when its size stays the same.
	writeFile(t, filepath.Join(root, "second"), nil)
	check(t, os.Chtimes(root, time.Now(), time.Unix(0, first.id.Mtime)))
	next := list(first, later)
	if len(next.entries) != 2 {
		t.Fatal("missed a new file")
	}
	check(t, os.Remove(filepath.Join(root, "first")))
	if got := list(next, later); len(got.entries) != 1 || got.entries[0].Name() != "second" {
		t.Fatal("missed removal")
	}
}

func TestScanCacheReappliesGitIgnoresAndRefusesSymlink(t *testing.T) {
	root, _ := setup(t)
	ctx := WithScanCache(context.Background(), new(ScanCache))
	writeText(t, root, "note.txt", "hello")
	writeText(t, root, ".gitignore", "note.txt\n")
	first, err := collectContext(ctx, root, loadHashCache(root).clock)
	if err != nil || first.local["note.txt"] {
		t.Fatal("ignored file", err)
	}
	writeText(t, root, ".gitignore", "other\n")
	second, err := collectContext(ctx, root, loadHashCache(root).clock)
	if err != nil || !second.local["note.txt"] {
		t.Fatal("ignored edits were missed", err)
	}
	check(t, os.Mkdir(filepath.Join(root, "album"), 0700))
	writeText(t, root, "album/p.jpg", "pixels")
	if _, err = collectContext(ctx, root, loadHashCache(root).clock); err != nil {
		t.Fatal(err)
	}
	check(t, os.Rename(filepath.Join(root, "album"), filepath.Join(root, "saved")))
	check(t, os.Symlink(t.TempDir(), filepath.Join(root, "album")))
	if _, err = collectContext(ctx, root, loadHashCache(root).clock); err == nil {
		t.Fatal("accepted directory replaced by symlink")
	}
}
