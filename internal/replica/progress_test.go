package replica

import (
	"strings"
	"testing"
	"time"
)

func TestCommitProgressInRecentEvents(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "gone.md", "old")
	must(t, r.SelectAll())
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	putFile(t, r, "photo.jpg", "photo")
	putFile(t, r, "note.md", "new")
	must(t, r.SelectFiles([]string{"photo.jpg", "note.md"}, "Stage"))
	must(t, r.SelectFiles([]string{"gone.md"}, "Remove"))
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	events := r.log.RecentEvents(r.Root)
	want := []string{"Commit · validating changes · 0/3", "Commit · writing Git objects · 0/2", "Commit · writing Git objects · 2/2", "Commit · creating commit", "Committed 3 paths", "Updating transfer status"}
	for i := len(events) - 1; i >= 0 && len(want) > 0; i-- {
		if strings.HasPrefix(events[i].Message, want[0]) {
			want = want[1:]
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing %v in %v", want, events)
	}
}

func TestCommitProgressDuringRepositoryLock(t *testing.T) {
	r := sharedTest(t)
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.progress("Commit", 10*time.Millisecond)
	p.update("Commit · writing Git objects", 4521, 11249, false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range r.log.RecentEvents(r.Root) {
			if strings.HasPrefix(e.Message, "Commit · writing Git objects · 4521/11249 · ") {
				p.close()
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	p.close()
	t.Fatal("no progress while repository was locked")
}

func TestCheckoutLoadInFullLog(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "photo.jpg", "photo")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	putFile(t, r, "note.md", "new")
	must(t, r.FileAction("note.md", "Add"))
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	var cold, warm bool
	for _, e := range r.log.Events(r.Root, 200) {
		if !strings.HasPrefix(e.Message, "Checkout ") || !strings.Contains(e.Message, " · Git ") {
			continue
		}
		if e.isRecent() {
			t.Fatal("checkout counters belong in Full log")
		}
		cold = cold || strings.Contains(e.Message, "blobs hashed 1 (5 bytes)")
		warm = warm || (strings.Contains(e.Message, "entries read 1 (3 bytes), reused 1") && strings.Contains(e.Message, "blobs hashed 0 (0 bytes), digests reused 1"))
	}
	if !cold || !warm {
		t.Fatal(r.log.Events(r.Root, 50))
	}
}
