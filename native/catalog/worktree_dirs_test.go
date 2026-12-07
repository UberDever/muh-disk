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
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first")
	list := func(old directoryListing, now time.Time) directoryListing {
		t.Helper()
		dir, err := os.Open(root)
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		id, err := identify(dir)
		if err != nil {
			t.Fatal(err)
		}
		listing, err := listWorktreeDir(dir, old, fileID{Dev: id.Dev, Ctime: now.UnixNano()})
		if err != nil {
			t.Fatal(err)
		}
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
	write("second")
	if err := os.Chtimes(root, time.Now(), time.Unix(0, first.id.Mtime)); err != nil {
		t.Fatal(err)
	}
	next := list(first, later)
	if len(next.entries) != 2 {
		t.Fatal("missed a new file")
	}
	if err := os.Remove(filepath.Join(root, "first")); err != nil {
		t.Fatal(err)
	}
	if got := list(next, later); len(got.entries) != 1 || got.entries[0].Name() != "second" {
		t.Fatal("missed removal")
	}
}

func TestScanCacheReappliesGitIgnoresAndRefusesSymlink(t *testing.T) {
	root, _ := setup(t)
	ctx := WithScanCache(context.Background(), new(ScanCache))
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("note.txt", "hello")
	write(".gitignore", "note.txt\n")
	first, err := collectContext(ctx, root, loadHashCache(root).clock)
	if err != nil || first.local["note.txt"] {
		t.Fatal("ignored file", err)
	}
	write(".gitignore", "other\n")
	second, err := collectContext(ctx, root, loadHashCache(root).clock)
	if err != nil || !second.local["note.txt"] {
		t.Fatal("ignored edits were missed", err)
	}
	if err = os.Mkdir(filepath.Join(root, "album"), 0700); err != nil {
		t.Fatal(err)
	}
	write("album/p.jpg", "pixels")
	if _, err = collectContext(ctx, root, loadHashCache(root).clock); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(filepath.Join(root, "album"), filepath.Join(root, "saved")); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(t.TempDir(), filepath.Join(root, "album")); err != nil {
		t.Fatal(err)
	}
	if _, err = collectContext(ctx, root, loadHashCache(root).clock); err == nil {
		t.Fatal("accepted directory replaced by symlink")
	}
}
