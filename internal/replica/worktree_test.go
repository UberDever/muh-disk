package replica

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sharedTest(t *testing.T) *Repo {
	t.Helper()
	r, err := OpenFolder(t.TempDir(), t.TempDir(), &Journal{})
	must(t, err)
	t.Cleanup(r.Close)
	return r
}
func putFile(t *testing.T, r *Repo, p, s string) {
	t.Helper()
	name := filepath.Join(r.Folder, p)
	must(t, os.MkdirAll(filepath.Dir(name), 0755))
	must(t, os.WriteFile(name, []byte(s), 0644))
}
func fileState(t *testing.T, r *Repo, p string) string {
	t.Helper()
	dir := filepath.Dir(p)
	if dir == "." {
		dir = ""
	}
	rows, err := r.Browse(dir)
	must(t, err)
	for _, row := range rows {
		if row.Path == p {
			return row.State
		}
	}
	return ""
}
func wantFile(t *testing.T, r *Repo, p, content string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.Folder, p))
	must(t, err)
	if string(b) != content {
		t.Fatalf("%s content %q", p, b)
	}
}

func TestSharedStageAllAndBrowse(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "notes/day.md", "one")
	putFile(t, r, "photo.jpg", "image")
	rows, err := r.Browse("")
	must(t, err)
	if len(rows) != 2 || !rows[0].Directory || rows[0].Path != "notes" || rows[1].State != Unstaged {
		t.Fatal(rows)
	}
	must(t, r.StageAll())
	if h, _ := r.Heads(); h != "" {
		t.Fatal("Stage all published HEAD")
	}
	must(t, r.FileAction("photo.jpg", "Unstage"))
	putFile(t, r, "notes/day.md", "two")
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	wantFile(t, r, "notes/day.md", "two")
	var b bytes.Buffer
	must(t, r.Read("notes/day.md", &b))
	if b.String() != "one" {
		t.Fatal(b.String())
	}
	must(t, r.FileAction("photo.jpg", "Add"))
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	must(t, os.Remove(filepath.Join(r.Folder, "notes/day.md")))
	must(t, r.StageAll())
	if fileState(t, r, "notes/day.md") != Removed {
		t.Fatal("missing removal")
	}
	must(t, r.FileAction("notes/day.md", "Restore"))
	wantFile(t, r, "notes/day.md", "two")
	must(t, r.FileAction("photo.jpg", "Remove"))
	if _, err := os.Stat(filepath.Join(r.Folder, "photo.jpg")); !os.IsNotExist(err) {
		t.Fatal("Remove left the photo on disk", err)
	}
	must(t, r.FileAction("photo.jpg", "Delete"))
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	if fileState(t, r, "photo.jpg") != "" {
		t.Fatal("deleted photo remains")
	}
	putFile(t, r, "new.txt", "x")
	must(t, r.FileAction("new.txt", "Delete"))
	if fileState(t, r, "new.txt") != "" {
		t.Fatal("deleted unstaged file remains")
	}
}
func TestSharedSyncPreservesEdits(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	putFile(t, a, "nested/a.txt", "1")
	putFile(t, a, "nested/b.jpg", "image")
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	wantFile(t, b, "nested/a.txt", "1")
	wantFile(t, b, "nested/b.jpg", "image")
	putFile(t, b, "nested/a.txt", "local")
	putFile(t, a, "nested/a.txt", "remote")
	must(t, os.Remove(filepath.Join(a.Folder, "nested/b.jpg")))
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	wantFile(t, b, "nested/a.txt", "local")
	if fileState(t, b, "nested/a.txt") != "Changed" || fileState(t, b, "nested/b.jpg") != "" {
		t.Fatal("wrong peer state")
	}
}
func TestSharedRepoAfterReinstallAndMigration(t *testing.T) {
	state, folder := t.TempDir(), t.TempDir()
	old, err := Open(state, "photos", &Journal{})
	must(t, err)
	must(t, old.Add("memories.txt", strings.NewReader("old")))
	must(t, old.Mark([]string{"memories.txt"}, "Stage"))
	must(t, old.CommitSync(nil))
	must(t, old.Add("pending.png", strings.NewReader("draft")))
	id := old.ID
	old.Close()
	r, err := OpenFolder(state, folder, &Journal{})
	must(t, err)
	must(t, r.checkoutFiles())
	if r.ID != id {
		t.Fatal("lost pairing")
	}
	wantFile(t, r, "memories.txt", "old")
	wantFile(t, r, "pending.png", "draft")
	r.Close()
	next, err := OpenFolder(t.TempDir(), folder, &Journal{})
	must(t, err)
	defer next.Close()
	must(t, next.checkoutFiles())
	if fileState(t, next, "memories.txt") != Present || fileState(t, next, "pending.png") != Unstaged {
		t.Fatal("lost shared files")
	}
	if _, err := os.Stat(filepath.Join(folder, ".muh-disk", "identity.pem")); !os.IsNotExist(err) {
		t.Fatal("shared private key")
	}
}

func TestMissingTransferAndFailedScanDoNotStageDeletes(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	putFile(t, a, "photo.jpg", "delayed")
	must(t, a.StageAll())
	must(t, a.CommitSync(nil))
	waitComplete(t, a)
	must(t, os.Remove(filepath.Join(a.Folder, "photo.jpg")))
	must(t, a.Sync([]Peer{pb}))
	b.Control([]string{"photo.jpg"}, false)
	must(t, b.StageAll())
	if b.StagedCount() != 0 || fileState(t, b, "photo.jpg") != Waiting {
		t.Fatal("staged a missing transfer")
	}
	putFile(t, b, "draft.md", "ok")
	must(t, b.FileAction("draft.md", "Add"))
	putFile(t, b, "invalid.md", "\x00")
	if err := b.StageAll(); err == nil {
		t.Fatal("accepted invalid note")
	}
	if b.StagedCount() != 1 {
		t.Fatal("partial staging replaced review")
	}
}

func TestLocalRemoveDeletesFileBeforeCommit(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "x.md", "saved")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	before, _ := r.Heads()
	must(t, r.FileAction("x.md", "Remove"))
	if _, err := os.Stat(filepath.Join(r.Folder, "x.md")); !os.IsNotExist(err) {
		t.Fatal("Remove left the note on disk", err)
	}
	if head, _ := r.Heads(); head != before || fileState(t, r, "x.md") != Removed {
		t.Fatal("Remove must stage the deletion without publishing it")
	}
	must(t, r.FileAction("x.md", "Restore"))
	wantFile(t, r, "x.md", "saved")
	must(t, r.FileAction("x.md", "Remove"))
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	if fileState(t, r, "x.md") != "" {
		t.Fatal("committed removal remained in Browse")
	}
}

// An oversized inline object must only affect the folder containing it.
// A recursive Git index scan would fail even when opening the root.
func TestBrowseReadsOnlyDirectChildren(t *testing.T) {
	r := sharedTest(t)
	oversized := make([]byte, (8<<20)+1)
	note := []byte("hello")
	must(t, r.db.Commit(map[string]*[]byte{
		"archive/deep/bad.txt": &oversized,
		"archive/day.md":       &note,
		"hello.md":             &note,
	}, "test"))
	putFile(t, r, "hello.md", "hello")
	putFile(t, r, "local/new.md", "new")
	rows, err := r.Browse("")
	must(t, err)
	if len(rows) != 3 || rows[0].Path != "archive" || !rows[0].Directory || rows[1].Path != "local" || rows[2].State != Present {
		t.Fatal(rows)
	}
	rows, err = r.Browse("archive")
	must(t, err)
	if len(rows) != 2 || rows[0].Path != "archive/deep" || !rows[0].Directory || rows[1].State != Waiting {
		t.Fatal(rows)
	}
	if _, err = r.Browse("archive/deep"); err == nil || !strings.Contains(err.Error(), "bad.txt") {
		t.Fatal(err)
	}
	if got := fileState(t, r, "local/new.md"); got != Unstaged {
		t.Fatal(got)
	}
}

func TestBrowseMissingFolderAndPendingSelections(t *testing.T) {
	r := sharedTest(t)
	const name = "documents/sub/note.md"
	putFile(t, r, name, "first")
	must(t, r.SelectAll())
	if got := fileState(t, r, name); got != Staged {
		t.Fatal(got)
	}
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	must(t, os.RemoveAll(filepath.Join(r.Folder, "documents")))
	for _, dir := range []string{"", "documents"} {
		rows, err := r.Browse(dir)
		must(t, err)
		if len(rows) != 1 || !rows[0].Directory {
			t.Fatal(rows)
		}
	}
	if got := fileState(t, r, name); got != Removed {
		t.Fatal(got)
	}
	putFile(t, r, name, "edited")
	if got := fileState(t, r, name); got != "Changed" {
		t.Fatal(got)
	}
}
