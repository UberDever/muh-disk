package catalog

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestReviewedBlobCacheDetectsSameSizeEditAfterReview(t *testing.T) {
	ctx := context.Background()
	root, n := setup(t)
	const p = "photo.png"
	file := filepath.Join(root, p)
	write := func(data string) {
		t.Helper()
		writeFile(t, file, []byte(data))
		old := time.Unix(1600000000, 0)
		check(t, os.Chtimes(file, old, old))
	}
	write("first")
	commit := func() {
		t.Helper()
		check(t, StageReviewed(ctx, root, n, nil, nil, DefaultRules(), nil, nil))
		check(t, gitstore.Commit(root, "snap"))
	}
	commit()
	expected := makeBlob(t, n, p, []byte("first"))
	lines, err := Changes(ctx, root, DefaultRules())
	if err != nil || len(lines) != 0 {
		t.Fatal(lines, err)
	}
	write("other")
	lines, err = Changes(ctx, root, DefaultRules())
	if err != nil || !slices.Contains(lines, "modified\t"+p) {
		t.Fatal(lines, err)
	}
	write("final")
	commit()
	actual, err := List(root)
	if err != nil || len(actual) != 1 || actual[0] == expected || actual[0] != makeBlob(t, n, p, []byte("final")) {
		t.Fatal(actual, err)
	}
	writeFile(t, filepath.Join(root, cacheDir, hashCacheFile), []byte("torn JSON"))
	lines, err = Changes(ctx, root, DefaultRules())
	if err != nil || len(lines) != 0 {
		t.Fatal(lines, err)
	}
}

func TestBlobCachePersistsOnlyVerifiedIdentities(t *testing.T) {
	root, _ := setup(t)
	file := filepath.Join(root, "test.png")
	writeFile(t, file, []byte("pixels"))
	f, err := os.Open(file)
	check(t, err)
	defer f.Close()
	id, err := identify(f)
	check(t, err)
	c := loadHashCache(root)
	if !c.trustworthy(id) {
		t.Skip("filesystem does not expose a usable ctime")
	}
	cid, err := c.hash(context.Background(), "test.png", f, id)
	check(t, err)
	c.save(root, map[string]bool{"test.png": true})
	reloaded := loadHashCache(root)
	hit, ok := reloaded.get("test.png", id)
	if !ok || hit.CID != cid {
		t.Fatal("cold process missed verified CID", hit)
	}
	reloaded.clock.Ctime = id.Ctime
	if _, ok := reloaded.get("test.png", id); ok {
		t.Fatal("trusted a racy timestamp")
	}
	reloaded.clock = fileID{}
	if _, ok := reloaded.get("test.png", id); ok {
		t.Fatal("trusted an unknown filesystem clock")
	}
}

func TestCoarseClockProbeAndSyntheticTimestamps(t *testing.T) {
	sec := int64(time.Second)
	a := fileID{Dev: 1, Ino: 2, Size: 20, Mtime: 100 * sec, Ctime: 200 * sec}
	b := a
	if clockAdvanced(a, b, a.Mtime) {
		t.Fatal("accepted same clock tick")
	}
	b.Ctime += sec
	if !clockAdvanced(a, b, a.Mtime) {
		t.Fatal("missed a coarse clock advancing across scans")
	}
	b.Mtime = b.Ctime
	if clockAdvanced(a, b, a.Mtime) {
		t.Fatal("accepted an overlapping write before mtime restoration")
	}
	a.Ctime = a.Mtime
	b = a
	if clockAdvanced(a, b, a.Mtime) {
		t.Fatal("accepted synthetic ctime")
	}
}

func TestClockProbeReusesIndependentInode(t *testing.T) {
	d, err := os.Open(t.TempDir())
	check(t, err)
	defer d.Close()
	probeClock(d)
	f, err := os.Stat(filepath.Join(d.Name(), clockFile))
	check(t, err)
	probeClock(d)
	again, err := os.Stat(filepath.Join(d.Name(), clockFile))
	if err != nil || !os.SameFile(f, again) {
		t.Fatal("clock probe replaced its inode", err)
	}
}
