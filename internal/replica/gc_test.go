package replica

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

func TestGCPreview6RemovalsAndPendingAdditions(t *testing.T) {
	r := sharedTest(t)
	retired := []string{"album/last.jpg", "again.jpg", "edit.jpg", "link/photo.jpg", "gone.jpg"}
	for _, p := range retired {
		putFile(t, r, p, p)
	}
	putFile(t, r, "keep.md", "inline note")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)

	// Preview 6 Remove changed only the registry. After commit its original
	// checkout entry was gone, while both the file and its locator survived.
	r.mu.Lock()
	entries, err := r.db.Entries("HEAD")
	must(t, err)
	err = r.updateDrafts(func(review map[string]Draft) error {
		for _, p := range retired {
			review[p] = Draft{Remove: true, Staged: true, Base: entryID(entries, p)}
		}
		return nil
	})
	r.mu.Unlock()
	must(t, err)
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	putFile(t, r, "never-tracked.jpg", "new addition")
	must(t, os.Remove(filepath.Join(r.Folder, "gone.jpg")))
	must(t, r.FileAction("never-tracked.jpg", "Add"))
	must(t, r.FileAction("never-tracked.jpg", "Unstage"))
	r.mu.Lock()
	c := r.cfg
	c.LocalRemovalsMigrated = false
	err = r.saveCfg(c)
	r.mu.Unlock()
	must(t, err)
	r.Close()

	again, err := OpenFolder(r.Root, r.Folder, &Journal{})
	must(t, err)
	must(t, again.checkoutFiles())
	if got := fileState(t, again, retired[0]); got != PendingGC {
		t.Fatalf("upgraded removal is %q", got)
	}
	if got := fileState(t, again, "never-tracked.jpg"); got != Unstaged {
		t.Fatalf("treated an uncommitted locator as a removal: %s", got)
	}
	putFile(t, again, "edit.jpg", "EDIT.JPG") // Same size, different bytes.
	must(t, again.FileAction("again.jpg", "Add"))
	must(t, again.StageAll())
	if got := again.StagedCount(); got != 3 {
		t.Fatalf("wanted explicit re-add, edit and new addition, got %d", got)
	}
	must(t, again.FileAction("edit.jpg", "Unstage"))
	must(t, again.FileAction("never-tracked.jpg", "Unstage"))
	again.Close()

	last, err := OpenFolder(r.Root, r.Folder, &Journal{})
	must(t, err)
	defer last.Close()
	must(t, os.Rename(filepath.Join(last.Folder, "link"), filepath.Join(last.Folder, "replacement")))
	must(t, os.Symlink("replacement", filepath.Join(last.Folder, "link")))
	putFile(t, last, "fresh/owner.jpg", retired[0])
	putFile(t, last, "gone.jpg", "gone.jpg") // New file at a path absent during upgrade.
	must(t, last.CollectGarbage())
	if _, err := os.Lstat(filepath.Join(last.Folder, "album")); !os.IsNotExist(err) {
		t.Fatalf("retired blob's empty parent: %v", err)
	}
	for p, content := range map[string]string{
		"again.jpg": "again.jpg", "edit.jpg": "EDIT.JPG", "keep.md": "inline note",
		"never-tracked.jpg": "new addition", "fresh/owner.jpg": retired[0], "replacement/photo.jpg": retired[3], "gone.jpg": "gone.jpg",
	} {
		wantFile(t, last, p, content)
	}
	if _, err := os.Readlink(filepath.Join(last.Folder, "link")); err != nil {
		t.Fatalf("GC removed an owner's symlink: %v", err)
	}
	if _, err := os.Stat(filepath.Join(last.index.dir, digest([]byte(retired[0]))+".sexpr")); !os.IsNotExist(err) {
		t.Fatalf("collected blob kept a resident locator: %v", err)
	}
	must(t, last.CollectGarbage())
	must(t, last.CommitSync(nil))
	waitComplete(t, last)
	if fileState(t, last, "again.jpg") != Present {
		t.Fatal("GC lost explicit re-add")
	}
}

func putLegacyObject(t *testing.T, store, p, content string) Node {
	t.Helper()
	for _, kind := range []string{"blocks", "files"} {
		must(t, os.MkdirAll(filepath.Join(store, kind), 0700))
	}
	data, err := (mimePolicy{}).encodeBlob(filepath.Join(store, "blocks"), p, strings.NewReader(content))
	must(t, err)
	n, _, err := (mimePolicy{}).parseNode(p, data)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(store, "files", n.SHA256), []byte(content), 0600))
	return n
}

func TestGCBothLegacyStoresRetainLiveChunksAndReviews(t *testing.T) {
	r := sharedTest(t)
	shared := strings.Repeat("x", chunkSize)
	photo, draft, garbage := shared+"photo", shared+"draft", shared+"retired"
	putFile(t, r, "live.jpg", photo)
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	must(t, r.Add("draft.jpg", strings.NewReader(draft))) // Unstaged review.
	for _, store := range r.oldStores() {
		putLegacyObject(t, store, "live.jpg", photo)
		putLegacyObject(t, store, "draft.jpg", draft)
		dead := putLegacyObject(t, store, "old.jpg", garbage)
		must(t, os.WriteFile(filepath.Join(store, "files", "owner.txt"), []byte("owner"), 0600))
		// A symlink and a replacement under a cache-shaped name are not
		// verified cache objects.
		must(t, os.Symlink(dead.SHA256, filepath.Join(store, "files", digest([]byte("link")))))
		must(t, os.WriteFile(filepath.Join(store, "files", digest([]byte("changed"))), []byte("replacement"), 0600))
	}
	putFile(t, r, "live.jpg", "external edit")
	must(t, r.CollectGarbage())
	wantFile(t, r, "live.jpg", "external edit")
	for _, store := range r.oldStores() {
		for _, data := range []string{photo, draft} {
			n, _, err := (mimePolicy{}).describeBlob("file.jpg", strings.NewReader(data), "")
			must(t, err)
			for _, name := range []string{"files/" + n.SHA256, "blocks/" + n.Manifest, "blocks/" + blockID([]byte(shared)), "blocks/" + blockID([]byte(data[chunkSize:]))} {
				if _, err := os.Stat(filepath.Join(store, name)); err != nil {
					t.Errorf("lost %s: %v", name, err)
				}
			}
		}
		n, _, err := (mimePolicy{}).describeBlob("old.jpg", strings.NewReader(garbage), "")
		must(t, err)
		for _, name := range []string{"files/" + n.SHA256, "blocks/" + n.Manifest, "blocks/" + blockID([]byte("retired"))} {
			if _, err := os.Stat(filepath.Join(store, name)); !os.IsNotExist(err) {
				t.Errorf("kept unreachable %s: %v", name, err)
			}
		}
		for _, name := range []string{"owner.txt", digest([]byte("link")), digest([]byte("changed"))} {
			_, err := os.Lstat(filepath.Join(store, "files", name))
			must(t, err)
		}
	}
	var data bytes.Buffer
	must(t, r.Read("live.jpg", &data))
	if data.String() != photo {
		t.Fatal("lost original live bytes")
	}
}

func TestGCPreservesLastRangeOfEditedLiveBlob(t *testing.T) {
	for _, source := range []string{"working file", "legacy whole file"} {
		t.Run(source, func(t *testing.T) {
			r := sharedTest(t)
			must(t, r.ConfigureArchive(t.TempDir(), 1))
			common := strings.Repeat("x", chunkSize)
			live, retired := common+"live", common+"retired"
			putFile(t, r, "live.jpg", live)
			putFile(t, r, "retired.jpg", retired)
			must(t, r.StageAll())
			must(t, r.CommitSync(nil))
			waitComplete(t, r)
			setLocalSince(t, r, "retired.jpg", time.Now().Unix()-2*secondsPerDay)
			must(t, r.RunArchive())
			waitComplete(t, r)
			copyPath := filepath.Join(r.Folder, "retired.jpg")
			if source == "legacy whole file" {
				must(t, os.MkdirAll(filepath.Join(r.store, "files"), 0700))
				cache := filepath.Join(r.store, "files", digest([]byte(retired)))
				must(t, os.Rename(copyPath, cache))
				copyPath = cache
			}
			putFile(t, r, "live.jpg", strings.Repeat("z", chunkSize)+"live")
			must(t, r.CollectGarbage())
			_, err := os.Stat(copyPath)
			must(t, err)
			var content bytes.Buffer
			must(t, r.Read("live.jpg", &content))
			if content.String() != live {
				t.Fatal("GC made a previously servable HEAD blob unavailable")
			}
			putFile(t, r, "live.jpg", live)
			must(t, r.CollectGarbage())
			if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
				t.Fatalf("kept the retired source after it became redundant: %v", err)
			}
		})
	}
}

func TestGCBusyAndActualCheckpointGuardCompletedFiles(t *testing.T) {
	r := openTest(t, "private")
	must(t, r.CommitSync(nil))
	head, _ := r.Heads()
	must(t, r.CommitSync(nil))
	second, _ := r.Heads()
	dead := putLegacyObject(t, r.store, "dead.jpg", "dead")
	name := filepath.Join(r.store, "files", dead.SHA256)
	checkKept := func() {
		t.Helper()
		must(t, r.CollectGarbage())
		_, err := os.Stat(name)
		must(t, err)
	}
	r.session.Lock()
	checkKept()
	r.session.Unlock()
	r.activity.RLock()
	checkKept()
	r.activity.RUnlock()
	r.mu.Lock()
	must(t, r.db.SetRef(gitdb.Checkpoint, head))
	r.mu.Unlock()
	checkKept() // Published snapshots still advertise the second checkpoint.
	r.mu.Lock()
	must(t, r.db.SetRef(gitdb.Checkpoint, second))
	r.mu.Unlock()
	must(t, r.CollectGarbage())
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatalf("manual collection of stale file: %v", err)
	}
}

func TestGCDuringLiveTransferCollectsOnlyAbandonedTemps(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	blocked, release := holdChunk(t, a, b, blockID([]byte("tail")))
	content := strings.Repeat("x", chunkSize) + "tail"
	putFile(t, a, "receiving/photo.jpg", content)
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{peerFor(b)}))
	awaitChunk(t, blocked)
	files, err := os.ReadDir(filepath.Join(b.Folder, "receiving"))
	must(t, err)
	if len(files) != 1 || !transferTempName(files[0].Name()) {
		t.Fatalf("active temp: %v", files)
	}
	active := filepath.Join("receiving", files[0].Name())
	sameName := filepath.Join("another-folder", files[0].Name())
	putFile(t, b, sameName, "abandoned at a different path")
	orphan := "receiving/.muh-disk-0123456789abcdef01234567.tmp"
	putFile(t, b, orphan, "interrupted")
	putFile(t, b, "receiving/owner.tmp", "ordinary")
	putFile(t, b, ".muh-disk/.muh-disk-0123456789abcdef01234567.tmp", "metadata")
	dead := putLegacyObject(t, b.store, "old.jpg", "old")
	must(t, b.CollectGarbage())
	for _, p := range []string{orphan, sameName} {
		if _, err := os.Stat(filepath.Join(b.Folder, p)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("orphan temp kept at %s: %v", p, err)
		}
	}
	for _, kept := range []string{filepath.Join(b.Folder, active), filepath.Join(b.store, "files", dead.SHA256)} {
		_, err := os.Stat(kept)
		must(t, err)
	}
	wantFile(t, b, "receiving/owner.tmp", "ordinary")
	wantFile(t, b, ".muh-disk/.muh-disk-0123456789abcdef01234567.tmp", "metadata")
	release()
	waitComplete(t, b)
	must(t, b.CollectGarbage())
	wantFile(t, b, "receiving/photo.jpg", content)
	if _, err := os.Stat(filepath.Join(b.store, "files", dead.SHA256)); !os.IsNotExist(err) {
		t.Fatalf("unused cache file after idle GC: %v", err)
	}
}
