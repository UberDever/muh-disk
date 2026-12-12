package replica

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubmitRechecksWholeSelection(t *testing.T) {
	for _, change := range []string{"same size", "deleted", "file type", "appeared"} {
		t.Run(change, func(t *testing.T) {
			r := sharedTest(t)
			putFile(t, r, "a.txt", "keep")
			putFile(t, r, "b.jpg", "old")
			must(t, r.StageAll())
			must(t, r.CommitSync(nil))
			remove := func() { must(t, os.Remove(filepath.Join(r.Folder, "b.jpg"))) }
			if change == "appeared" {
				remove()
			}
			must(t, r.SelectFiles([]string{"a.txt", "b.jpg"}, "Remove"))
			switch change {
			case "same size", "appeared":
				putFile(t, r, "b.jpg", "new")
			case "deleted":
				remove()
			case "file type":
				remove()
				must(t, os.Mkdir(filepath.Join(r.Folder, "b.jpg"), 0700))
			}
			if err := r.SubmitSelection(); err == nil || !strings.Contains(err.Error(), "b.jpg") {
				t.Fatal(err)
			}
			if r.SelectionCount() != 2 || r.StagedCount() != 0 {
				t.Fatal("lost selection or applied removals")
			}
			wantFile(t, r, "a.txt", "keep")
			must(t, r.SelectFiles([]string{"a.txt"}, "Restore"))
			must(t, r.ClearSelection())
		})
	}
}

func TestReviewCancelSubmitAndPublish(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "note.txt", "one")
	must(t, r.SelectAll())
	must(t, r.SelectFiles([]string{"note.txt"}, "Unstage"))
	if fileState(t, r, "note.txt") != Unstaged {
		t.Fatal("new file lost original state")
	}
	must(t, r.SelectAll())
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	putFile(t, r, "note.txt", "two")
	must(t, r.SelectAll())
	must(t, r.SelectFiles([]string{"note.txt"}, "Unstage"))
	if fileState(t, r, "note.txt") != "Changed" {
		t.Fatal("edit lost original state")
	}
	must(t, r.SelectFiles([]string{"note.txt"}, "Discard"))
	wantFile(t, r, "note.txt", "two")
	must(t, r.ClearSelection())
	wantFile(t, r, "note.txt", "two")
	must(t, r.SelectFiles([]string{"note.txt"}, "Discard"))
	must(t, r.SubmitSelection())
	wantFile(t, r, "note.txt", "one")
	putFile(t, r, "note.txt", "new")
	putFile(t, r, "image.jpg", "jpg")
	must(t, r.SelectAll())
	must(t, r.SubmitSelection())
	putFile(t, r, "note.txt", "later")
	putFile(t, r, "image.jpg", "lat")
	must(t, r.CommitSync(nil))
	entries, err := r.db.Entries("HEAD")
	must(t, err)
	if string(entries["note.txt"]) != "new" {
		t.Fatal("committed later note")
	}
	id, err := (mimePolicy{}).contentID("image.jpg", entries["image.jpg"])
	must(t, err)
	if id != digest([]byte("jpg")) {
		t.Fatal("committed later blob")
	}
	wantFile(t, r, "note.txt", "later")
	wantFile(t, r, "image.jpg", "lat")
	must(t, r.SelectFiles([]string{"note.txt"}, "Discard"))
	must(t, r.SubmitSelection())
	must(t, r.SelectFiles([]string{"note.txt"}, "Remove"))
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	putFile(t, r, "note.txt", "new")
	if fileState(t, r, "note.txt") != Unstaged {
		t.Fatal("recreated path is tracked")
	}
}

func TestManualSyncAfterRefusalReceivesAudio(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	b.Close()
	values := map[string]string{"cover.m4a": "test audio one", "cover.opus": "test audio two"}
	for p, v := range values {
		putFile(t, a, p, v)
	}
	must(t, a.SelectAll())
	must(t, a.SubmitSelection())
	if err := a.CommitSync([]Peer{pb}); err == nil {
		t.Fatal("expected connection refusal")
	}
	head, _ := a.Heads()
	if head == "" {
		t.Fatal("lost offline commit")
	}
	reopened, err := OpenFolder(b.Root, b.Folder, new(Journal))
	must(t, err)
	defer reopened.Close()
	must(t, a.Sync([]Peer{pb}))
	waitComplete(t, reopened)
	h, old := reopened.Heads()
	if h != head || old != head {
		t.Fatalf("receiver HEAD %s OLD_HEAD %s, expected %s", h, old, head)
	}
	for p, v := range values {
		wantFile(t, reopened, p, v)
	}
}

func TestSelectionDoesNotRemoveWaitingBlob(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	bytes := "remote bytes"
	putFile(t, a, "image.jpg", bytes)
	blocked, resume := holdChunk(t, a, b, blockID([]byte(bytes)))
	defer resume()
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{peerFor(b)}))
	awaitChunk(t, blocked)
	must(t, b.SelectAll())
	if b.SelectionCount() != 0 {
		t.Fatal("Stage all removed a missing incoming blob")
	}
	must(t, b.SelectFiles([]string{"image.jpg"}, "Remove"))
	resume()
	waitComplete(t, b)
	if err := b.SubmitSelection(); err == nil || b.SelectionCount() != 1 {
		t.Fatal("appearing transfer must invalidate selection", err)
	}
	wantFile(t, b, "image.jpg", bytes)
}

func TestStageScanFeedbackAndCancel(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "first.txt", "a")
	must(t, r.SelectAll())
	events := r.log.RecentEvents(r.Root)
	if len(events) < 2 || !strings.Contains(events[0].Message, "Stage complete · 1 selected") || !strings.Contains(events[1].Message, "scanning") {
		t.Fatalf("missing scan feedback: %+v", events)
	}
	putFile(t, r, "second.txt", "b")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.treeMu.Lock()
	cancel()
	err := r.SelectAllContext(ctx)
	r.treeMu.Unlock()
	if !errors.Is(err, context.Canceled) || r.SelectionCount() != 1 || r.StagedCount() != 0 {
		t.Fatalf("cancel changed review: %v", err)
	}
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	if _, ok := registry(t, r)["second.txt"]; ok {
		t.Fatal("cancelled scan submitted a file")
	}
	must(t, r.SelectAll())
	must(t, r.SubmitSelection())
	must(t, r.SelectAll())
	if !strings.Contains(r.log.RecentEvents(r.Root)[0].Message, "Stage complete · 0 selected") {
		t.Fatal("missing empty result")
	}
}

func TestCancelSubmitBeforeApply(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "note.txt", "original")
	putFile(t, r, "photo.jpg", "keep")
	must(t, r.SelectAll())
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	putFile(t, r, "note.txt", "edited")
	must(t, r.SelectFiles([]string{"note.txt"}, "Discard"))
	must(t, r.SelectFiles([]string{"photo.jpg"}, "Remove"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.SubmitSelectionContext(ctx, cancel); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel returned %v", err)
	}
	wantFile(t, r, "note.txt", "edited")
	wantFile(t, r, "photo.jpg", "keep")
	if r.SelectionCount() != 2 || r.StagedCount() != 0 {
		t.Fatal("cancellation changed review")
	}
	if got := r.log.RecentEvents(r.Root)[0].Message; !strings.HasPrefix(got, "Submit cancelled") {
		t.Fatal(got)
	}
	must(t, r.SubmitSelection())
	wantFile(t, r, "note.txt", "original")
	if _, err := os.Stat(filepath.Join(r.Folder, "photo.jpg")); !os.IsNotExist(err) {
		t.Fatal("removal missing after retry", err)
	}
	if got := r.log.RecentEvents(r.Root)[0].Message; !strings.HasPrefix(got, "Submitted 2 file choices") {
		t.Fatal(got)
	}
}

func TestStageOversizedInline(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "large.txt", "original")
	must(t, r.SelectAll())
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	large := strings.Repeat("x", noteLimit+1)
	putFile(t, r, "large.txt", large)
	putFile(t, r, "limit.md", large[:noteLimit])
	putFile(t, r, "blob.jpg", large)
	for _, err := range []error{r.SelectAll(), r.SelectFiles([]string{"limit.md", "large.txt"}, "Stage")} {
		if err == nil || !strings.Contains(err.Error(), "large.txt · text/plain") || r.SelectionCount() != 0 {
			t.Fatal(err)
		}
	}
	must(t, r.SelectEligibleContext(t.Context()))
	if r.SelectionCount() != 2 || r.choices["large.txt"].Action != "" {
		t.Fatal("wrong selection")
	}
	found := false
	for _, e := range r.log.RecentEvents(r.Root) {
		if strings.Contains(e.Message, "1 skipped") {
			found = true
		}
	}
	if !found {
		t.Fatal("missing skip warning")
	}
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	wantFile(t, r, "large.txt", large)
	s, err := r.snapshot()
	must(t, err)
	if string(s.entries["large.txt"]) != "original" || len(s.entries["limit.md"]) != noteLimit || len(s.entries["blob.jpg"]) > 4096 {
		t.Fatal("wrong committed contents")
	}
}

func TestSubmitStageBatchRechecksEachFile(t *testing.T) {
	for _, name := range []string{"z.txt", "z.jpg"} {
		for _, change := range []string{"deleted", "same size", "symlink"} {
			t.Run(name+"/"+change, func(t *testing.T) {
				r := sharedTest(t)
				putFile(t, r, "a.txt", "first")
				putFile(t, r, name, "first")
				must(t, r.SelectEligibleContext(t.Context()))
				p := filepath.Join(r.Folder, name)
				switch change {
				case "deleted":
					must(t, os.Remove(p))
				case "same size":
					putFile(t, r, name, "other")
				case "symlink":
					must(t, os.Remove(p))
					must(t, os.Symlink("a.txt", p))
				}
				if err := r.SubmitSelection(); err == nil || !strings.Contains(err.Error(), name) {
					t.Fatal(err)
				}
				if r.SelectionCount() != 2 || r.StagedCount() != 0 {
					t.Fatal("partial submission")
				}
				must(t, os.RemoveAll(p))
				putFile(t, r, name, "first")
				must(t, r.SubmitSelection())
				if r.StagedCount() != 2 {
					t.Fatal("retry failed")
				}
			})
		}
	}
}

func TestSubmitEarlyFileDisappearsDuringCapture(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "a.txt", "first")
	putFile(t, r, "z.jpg", "last")
	must(t, r.SelectAll())
	r.log.SetNotify(func() {
		if strings.Contains(r.log.Events(r.Root, 1)[0].Message, "Recorded first verified local presence") {
			must(t, os.Remove(filepath.Join(r.Folder, "a.txt")))
		}
	})
	defer r.log.SetNotify(nil)
	if err := r.SubmitSelection(); err == nil || !strings.Contains(err.Error(), "a.txt") || r.StagedCount() != 0 || r.SelectionCount() != 2 {
		t.Fatal(err)
	}
}
