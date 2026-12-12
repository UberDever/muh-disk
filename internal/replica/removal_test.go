package replica

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

func TestOfflineRemoveRestoreFromPeerAndAcceptTheirs(t *testing.T) {
	tablet, phone := sharedTest(t), sharedTest(t)
	peer := peerFor(phone)
	must(t, tablet.Peer(peer, false))
	must(t, phone.Peer(peerFor(tablet), false))
	const p = "album/photo.jpg"
	putFile(t, tablet, p, "original")
	must(t, tablet.StageAll())
	must(t, tablet.CommitSync([]Peer{peer}))
	waitComplete(t, phone)

	// Until publication, only the initiating device loses the working file.
	must(t, tablet.FileAction(p, "Remove"))
	must(t, tablet.checkoutFiles())
	if _, err := os.Stat(filepath.Join(tablet.Folder, p)); !os.IsNotExist(err) {
		t.Fatal("local checkout restored a staged removal", err)
	}
	wantFile(t, phone, p, "original")
	must(t, tablet.FileAction(p, "Restore"))
	deadline := time.Now().Add(8 * time.Second)
	for fileState(t, tablet, p) != Present {
		if time.Now().After(deadline) {
			t.Fatal("Restore did not fetch the photo", tablet.Transfers())
		}
		time.Sleep(10 * time.Millisecond)
	}
	wantFile(t, tablet, p, "original")

	must(t, tablet.FileAction(p, "Remove"))
	must(t, tablet.CommitSync(nil))
	waitComplete(t, tablet)
	putFile(t, phone, p, "edited on phone")
	must(t, phone.StageAll())
	must(t, phone.CommitSync(nil))
	if err := tablet.Sync([]Peer{peer}); !errors.Is(err, gitdb.ErrConflict) {
		t.Fatalf("delete/modify conflict returned %v", err)
	}
	must(t, tablet.Resolve(2))
	must(t, tablet.Sync([]Peer{peer}))
	waitComplete(t, tablet)
	wantFile(t, tablet, p, "edited on phone")

	must(t, tablet.FileAction(p, "Remove"))
	must(t, tablet.CommitSync([]Peer{peer}))
	waitComplete(t, phone)
	if _, err := os.Stat(filepath.Join(phone.Folder, "album")); !os.IsNotExist(err) {
		t.Fatal("phone retained the removed photo's folder", err)
	}
	for r, messages := range map[*Repo][]string{
		tablet: {"Staged Git removal", "Removed local file", "Committed Git removal"},
		phone:  {"Applied incoming Git removal"},
	} {
		for _, message := range messages {
			found := false
			for _, event := range r.log.Events(r.Root, 2000) {
				if strings.Contains(event.Message, message) && strings.Contains(event.Message, p) {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing %q log for %s", message, p)
			}
		}
	}
}

func TestInterruptedRemoveRecoversOnlyRequestedBytes(t *testing.T) {
	root, folder := t.TempDir(), t.TempDir()
	r, err := OpenFolder(root, folder, &Journal{})
	must(t, err)
	putFile(t, r, "remove.jpg", "old")
	putFile(t, r, "edited.jpg", "old")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	r.Close()
	entries, err := r.db.Entries("HEAD")
	must(t, err)
	pending := map[string]Draft{}
	for p := range entries {
		pending[p] = Draft{Staged: true, Remove: true, Base: entryID(entries, p), Erase: digest([]byte("old"))}
	}
	must(t, writeJSON(filepath.Join(root, "review.json"), pending))
	putFile(t, r, "edited.jpg", "new")
	restarted, err := OpenFolder(root, folder, &Journal{})
	must(t, err)
	defer restarted.Close()
	if _, err := os.Stat(filepath.Join(folder, "remove.jpg")); !os.IsNotExist(err) {
		t.Fatal("pending removal did not finish", err)
	}
	wantFile(t, restarted, "edited.jpg", "new")
	putFile(t, restarted, "remove.jpg", "new local file")
	must(t, restarted.CommitSync(nil))
	waitComplete(t, restarted)
	wantFile(t, restarted, "remove.jpg", "new local file")
	wantFile(t, restarted, "edited.jpg", "new")
}

func TestRemoveSelectionChecksEveryFileAndReportsMissingRestore(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "first.jpg", "first")
	putFile(t, r, "second.jpg", "second")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	putFile(t, r, "second.jpg", "outside edit")
	paths := []string{"first.jpg", "second.jpg"}
	if err := r.Mark(paths, "Git remove"); err == nil {
		t.Fatal("Remove accepted a changed file")
	}
	wantFile(t, r, "first.jpg", "first")
	wantFile(t, r, "second.jpg", "outside edit")
	if r.StagedCount() != 0 {
		t.Fatal("part of the selection was staged")
	}
	must(t, r.FileAction("first.jpg", "Remove"))
	must(t, r.FileAction("first.jpg", "Restore"))
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		for _, job := range r.Transfers() {
			if job.Path == "first.jpg" && job.State == "Failed" && strings.Contains(job.Error, digest([]byte("first"))) {
				if r.StagedCount() != 0 {
					t.Fatal("failed transfer left a Git removal staged")
				}
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected a missing blob error with its digest, got %v", r.Transfers())
}
