package replica

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func makeWorkFolder(t *testing.T, r *Repo, dir string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Join(r.Folder, dir), 0755))
}

func wantWorkFolder(t *testing.T, r *Repo, dir string) {
	t.Helper()
	info, err := os.Lstat(filepath.Join(r.Folder, dir))
	must(t, err)
	if !info.IsDir() {
		t.Fatalf("%s changed type: %s", dir, info.Mode())
	}
}

func wantWorkPathGone(t *testing.T, r *Repo, name string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(r.Folder, name)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %s to be gone, stat returned %v", name, err)
	}
}

func TestDeletePrunesParentsAndPreservesRestore(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "single/only.txt", "unstaged")
	must(t, r.FileAction("single/only.txt", "Delete"))
	wantWorkPathGone(t, r, "single")
	wantWorkFolder(t, r, ".")

	const note = "notes/2026/dec/diary.md"
	putFile(t, r, note, "committed")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	must(t, r.FileAction(note, "Remove"))
	wantWorkPathGone(t, r, "notes")
	rootRows, err := r.Browse("")
	must(t, err)
	if !slices.ContainsFunc(rootRows, func(row WorkFile) bool { return row.Path == "notes" && row.Directory }) || fileState(t, r, note) != Removed {
		t.Fatalf("missing virtual path to Restore: %v", rootRows)
	}
	must(t, r.FileAction(note, "Restore"))
	wantFile(t, r, note, "committed")
	if got := fileState(t, r, note); got != Present {
		t.Fatalf("restored note state %s", got)
	}
	must(t, r.FileAction(note, "Remove"))
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	rows, err := r.Browse("")
	must(t, err)
	if len(rows) != 0 {
		t.Fatalf("committed removal still visible: %v", rows)
	}
	wantWorkFolder(t, r, ".muh-disk/registry.git")
}

func TestFolderMenuDeleteAndRemoveKeepUnselectedFiles(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "album/keep.md", "tracked")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	putFile(t, r, "album/nested/remove.md", "unstaged")
	makeWorkFolder(t, r, "album/old/empty")
	makeWorkFolder(t, r, "unrelated/empty")
	contents, err := r.FolderContents("album")
	must(t, err)
	putFile(t, r, "album/nested/new.txt", "added after listing")
	putFile(t, r, "album/nested/.nomedia", "hidden")
	var deleted []string
	for _, file := range contents.Files {
		if slices.Contains(file.Actions(), "Delete") {
			must(t, r.FileAction(file.Path, "Delete"))
			deleted = append(deleted, file.Path)
		}
	}
	must(t, r.DeleteEmptyFolders(contents))
	if !slices.Equal(deleted, []string{"album/nested/remove.md"}) {
		t.Fatalf("deleted %v", deleted)
	}
	wantFile(t, r, "album/keep.md", "tracked")
	wantFile(t, r, "album/nested/new.txt", "added after listing")
	wantFile(t, r, "album/nested/.nomedia", "hidden")
	wantWorkPathGone(t, r, "album/old")
	wantWorkFolder(t, r, "unrelated/empty")

	makeWorkFolder(t, r, "album/previously-empty/child")
	contents, err = r.FolderContents("album")
	must(t, err)
	for _, file := range contents.Files {
		if slices.Contains(file.Actions(), "Remove") {
			must(t, r.FileAction(file.Path, "Remove"))
		}
	}
	must(t, r.DeleteEmptyFolders(contents))
	wantWorkPathGone(t, r, "album/keep.md")
	wantWorkPathGone(t, r, "album/previously-empty")
	wantFile(t, r, "album/nested/new.txt", "added after listing")
	wantFile(t, r, "album/nested/.nomedia", "hidden")
	if got := fileState(t, r, "album/keep.md"); got != Removed {
		t.Fatalf("removed file state %s", got)
	}
}

func TestFolderMenuRemovesOldEmptyTree(t *testing.T) {
	r := sharedTest(t)
	makeWorkFolder(t, r, "old/album/one")
	makeWorkFolder(t, r, "old/album/two/three")
	makeWorkFolder(t, r, "unselected/empty")
	contents, err := r.FolderContents("old/album")
	must(t, err)
	if len(contents.Files) != 0 {
		t.Fatal(contents.Files)
	}
	must(t, r.DeleteEmptyFolders(contents))
	must(t, r.DeleteEmptyFolders(contents))
	wantWorkPathGone(t, r, "old")
	wantWorkFolder(t, r, "unselected/empty")
	wantWorkFolder(t, r, ".")
}

func TestFolderMenuCleanupKeepsReplacementsAndHiddenEntries(t *testing.T) {
	r := sharedTest(t)
	for _, dir := range []string{"album/became-file", "album/became-link/empty", "album/incoming", "album/stale", "unselected/empty"} {
		makeWorkFolder(t, r, dir)
	}
	contents, err := r.FolderContents("album")
	must(t, err)
	must(t, os.Remove(filepath.Join(r.Folder, "album/became-file")))
	putFile(t, r, "album/became-file", "new file")
	must(t, os.Rename(filepath.Join(r.Folder, "album/became-link"), filepath.Join(r.Folder, "moved")))
	must(t, os.Symlink("../unselected", filepath.Join(r.Folder, "album/became-link")))
	const temp = "album/incoming/.muh-disk-0123456789abcdef01234567.tmp"
	putFile(t, r, temp, "in progress")
	makeWorkFolder(t, r, "album/new-empty")
	must(t, r.DeleteEmptyFolders(contents))
	wantFile(t, r, "album/became-file", "new file")
	wantFile(t, r, temp, "in progress")
	target, err := os.Readlink(filepath.Join(r.Folder, "album/became-link"))
	must(t, err)
	if target != "../unselected" {
		t.Fatal(target)
	}
	wantWorkFolder(t, r, "unselected/empty")
	wantWorkFolder(t, r, "moved/empty")
	wantWorkFolder(t, r, "album/new-empty")
	wantWorkPathGone(t, r, "album/stale")
}

func TestEmptyFolderRemovalRejectsRootAndReservedPaths(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	must(t, err)
	defer root.Close()
	must(t, root.MkdirAll("album/leaf", 0755))
	must(t, root.Remove("album/leaf"))
	pruneEmptyParents(root, "album/leaf")
	if _, err := root.Stat("album"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("parent left behind after another process pruned the leaf: %v", err)
	}
	for _, dir := range []string{"", ".", "..", "../outside", "/absolute", "sub/..", ".muh-disk", "sub/.GIT", ".muh-disk-init-x/sub"} {
		if err := removeEmptyDir(root, dir); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("rmdir %q: %v", dir, err)
		}
		pruneEmptyParents(root, dir)
	}
	if _, err := os.Stat(root.Name()); err != nil {
		t.Fatal(err)
	}
}

func TestCheckoutPrunesRemovedNoteParents(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	const note = "notes/nested/deep.md"
	putFile(t, a, note, "from phone")
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	wantFile(t, b, note, "from phone")
	must(t, a.FileAction(note, "Remove"))
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	wantWorkPathGone(t, b, "notes")
	wantWorkPathGone(t, a, "notes")
}

func TestFolderMenuIsolatedFromUnrelatedGitEntries(t *testing.T) {
	r := sharedTest(t)
	bad := make([]byte, (8<<20)+1)
	data := []byte("original")
	const name = "docs/one.sdr/nested/one.md"
	must(t, r.db.Commit(map[string]*[]byte{"docs/other/bad.txt": &bad, name: &data}, "test"))
	putFile(t, r, name, "edited")
	contents, err := r.FolderContents("docs/one.sdr")
	must(t, err)
	if len(contents.Files) != 1 || contents.Files[0].Path != name || contents.Files[0].State != "Changed" {
		t.Fatal(contents.Files)
	}
	must(t, r.SelectFiles([]string{name}, "Stage"))
	contents, err = r.FolderContents("docs/one.sdr")
	must(t, err)
	if len(contents.Files) != 1 || contents.Files[0].Pending != "Stage" {
		t.Fatal(contents.Files)
	}
	must(t, r.SelectFiles([]string{name}, "Unstage"))
	if _, err = r.FolderContents("docs/other"); err == nil {
		t.Fatal("expected invalid sibling entry")
	}
}

func TestFolderMenuCancelWhileWaiting(t *testing.T) {
	r := sharedTest(t)
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := r.FolderContentsContext(ctx, "docs")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
