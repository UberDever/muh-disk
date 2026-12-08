package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestDailyScheduleUsesLocalClockAndCatchesUp(t *testing.T) {
	a := testRepo(t, "phone")
	zone := time.FixedZone("device", 3*3600)
	now := time.Date(2026, 12, 8, 21, 31, 0, 0, zone)
	a.SetScheduleClock(func() time.Time { return now })
	for _, at := range []string{"9:30", "24:00", "21:60", "21", ""} {
		if _, err := a.Do(t.Context(), "schedule", "set", at); err == nil {
			t.Fatalf("accepted %q", at)
		}
	}
	retentionCommand(t, a, "schedule", "set", "21:30")
	s := a.view().Schedule
	if s.NextDay != "2026-12-09" || s.Due(now) || s.Due(now.AddDate(0, 0, 1).Add(-2*time.Minute)) || !s.Due(now.AddDate(0, 0, 1).Add(-time.Minute)) {
		t.Fatalf("wrong first due date %+v", s)
	}
	scheduledWrite(t, a, "new.txt", "offline")
	later := now.AddDate(0, 0, 2).Add(-12 * time.Hour)
	check(t, a.RunScheduled(t.Context(), later))
	state := a.view().Schedule
	if state.State != "Waiting" || state.LastRun != "" || state.NextDay != s.NextDay {
		t.Fatalf("lost offline due date %+v", state)
	}
	if h, err := gitstore.Head(a.root); err != nil || h != "" {
		t.Fatalf("committed without a peer %s %v", h, err)
	}
	reopened := openTestRepo(t, a.root)
	defer reopened.Close()
	if st := reopened.view().Schedule; st != state || !st.Due(later) {
		t.Fatal(st)
	}
	retentionCommand(t, reopened, "schedule", "off")
	if err := reopened.RunScheduled(t.Context(), later); err != nil || reopened.view().Schedule.Due(later) {
		t.Fatal(err)
	}
}

func scheduledPair(t *testing.T) (*Engine, *Engine, time.Time) {
	t.Helper()
	a, b := onlinePair(t)
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	for _, e := range []*Engine{a, b} {
		e.SetScheduleClock(func() time.Time { return at })
		retentionCommand(t, e, "schedule", "set", "12:00")
	}
	return a, b, at
}

func TestAutomaticUpdateAddsAndDownloadsWithReachablePeers(t *testing.T) {
	a, b, clock := scheduledPair(t)
	write := func(e *Engine, name string, data []byte) {
		t.Helper()
		check(t, os.WriteFile(filepath.Join(e.root, name), data, 0600))
	}
	run := func(e *Engine, when time.Time) {
		t.Helper()
		check(t, e.RunScheduled(t.Context(), when))
		if s := e.view().Schedule; s.State != "Completed" {
			t.Fatalf("schedule did not complete: %+v", s)
		}
	}
	write(a, "tracked.txt", []byte("first"))
	run(a, clock)
	run(b, clock)
	original(t, b, "tracked.txt", []byte("first"))
	later := clock.AddDate(0, 0, 1)
	photo := bytes.Repeat([]byte{0xff, 0xd8, 0xff, 0xe0, 0, 16}, 1000)
	write(a, "tracked.txt", []byte("local edit"))
	write(a, "new.txt", []byte("new"))
	write(a, "picture.jpg", photo)
	run(a, clock.Add(time.Hour)) // already ran today
	if _, err := os.Stat(filepath.Join(b.root, "new.txt")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	run(a, later)
	run(b, later)
	original(t, a, "tracked.txt", []byte("local edit"))
	original(t, b, "tracked.txt", []byte("first"))
	original(t, b, "new.txt", []byte("new"))
	original(t, b, "picture.jpg", photo)
	if got := b.view().Jobs; len(got) != 1 || !got[0].Scheduled || !got[0].Acknowledged {
		t.Fatal(got)
	}
	if !strings.Contains(b.view().Schedule.Detail, "Received 1 new blobs.") {
		t.Fatal(b.view().Schedule)
	}
	// A local removal after receipt is a user decision, including for daily downloads.
	check(t, os.Remove(filepath.Join(b.root, "picture.jpg")))
	run(b, later.AddDate(0, 0, 1))
	original(t, b, "picture.jpg", nil)
}

func TestManualTickLeavesScheduledJobForLANAdmission(t *testing.T) {
	e := testRepo(t, "pc")
	if err := e.update(func(s *record) {
		s.Jobs = []Job{{Path: "image.jpg", State: "waiting", Scheduled: true, Error: "interrupted"}}
	}); err != nil {
		t.Fatal(err)
	}
	check(t, e.Tick(context.Background()))
	if j := e.view().Jobs[0]; j.Error != "interrupted" || !j.Scheduled {
		t.Fatal(j)
	}
	if _, err := e.QueueJob(t.Context(), "resume", "image.jpg"); err != nil {
		t.Fatal(err)
	}
	if j := e.view().Jobs[0]; j.Scheduled || j.State != "queued" {
		t.Fatal(j)
	}
}

func TestScheduledDisputeLeavesBothCopiesAndSyncsOtherFiles(t *testing.T) {
	a, b, clock := scheduledPair(t)
	scheduledWrite(t, a, "base.txt", "original")
	check(t, a.RunScheduled(t.Context(), clock))
	check(t, b.RunScheduled(t.Context(), clock))
	// User explicitly commits both a change and a new file on the peer.
	scheduledWrite(t, a, "base.txt", "changed on peer")
	scheduledWrite(t, a, "new-both.txt", "peer copy")
	scheduledWrite(t, a, "peer-only.txt", "from peer")
	for _, name := range []string{"base.txt", "new-both.txt", "peer-only.txt"} {
		check(t, gitstore.Stage(a.root, []string{name}))
	}
	check(t, gitstore.Commit(a.root, "reviewed on peer"))
	retentionCommand(t, a, "repo", "push")
	scheduledWrite(t, b, "base.txt", "local edit")
	scheduledWrite(t, b, "new-both.txt", "my unreviewed copy")
	scheduledWrite(t, b, "local-only.txt", "from here")
	check(t, b.RunScheduled(t.Context(), clock.AddDate(0, 0, 1)))
	if s := b.ScheduleStatus(); s.State != "Completed" || !strings.Contains(s.Detail, "manual review") {
		t.Fatalf("missing dispute: %+v", s)
	}
	original(t, b, "base.txt", []byte("local edit"))
	original(t, b, "new-both.txt", []byte("my unreviewed copy"))
	original(t, b, "peer-only.txt", []byte("from peer"))
	// Inspect the exact Git tree published by b in a clean worktree.
	observer := testRepo(t, "observer")
	var pack bytes.Buffer
	check(t, gitstore.Export(b.root, &pack))
	tip := b.view().Published.Commit
	check(t, gitstore.Integrate(observer.root, b.node.ID(), tip, &pack))
	original(t, observer, "base.txt", []byte("original"))
	original(t, observer, "new-both.txt", nil)
	original(t, observer, "peer-only.txt", []byte("from peer"))
	original(t, observer, "local-only.txt", []byte("from here"))
}

func TestSameTimeSchedulesFinishLatePeerPublication(t *testing.T) {
	a, b, at := scheduledPair(t)
	scheduledWrite(t, a, "from-desktop.txt", "desktop")
	scheduledWrite(t, b, "from-phone.txt", "phone")
	scheduledWrite(t, b, "photo.jpg", "\xff\xd8\xff\xe0\x00\x10test")
	check(t, a.RunScheduled(t.Context(), at))
	// The phone finishes its daily scan after the desktop is already done.
	scheduledWrite(t, a, "after-cutoff.txt", "tomorrow")
	wake := make(chan struct{}, 1)
	a.SetScheduleWake(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	check(t, b.RunScheduled(t.Context(), at))
	select {
	case <-wake:
	default:
		t.Fatal("durable late publication did not wake the receiver")
	}
	if !a.ScheduleStatus().Finishing || !a.view().hasSameSlotWork() {
		t.Fatal("late publication did not wake completed schedule")
	}
	check(t, a.RunScheduled(t.Context(), at.Add(5*time.Second)))
	original(t, a, "from-phone.txt", []byte("phone"))
	original(t, a, "photo.jpg", []byte("\xff\xd8\xff\xe0\x00\x10test"))
	original(t, b, "from-desktop.txt", []byte("desktop"))
	tracked, err := gitstore.Tracked(a.root)
	check(t, err)
	for _, p := range tracked {
		if p == "after-cutoff.txt" {
			t.Fatal("same-slot receive committed new local edits")
		}
	}
	if a.view().hasSameSlotWork() {
		t.Fatal("completed slot will repeat")
	}
	if s := a.ScheduleStatus(); s.NextDay != "2026-12-09" || s.State != "Completed" {
		t.Fatal(s)
	}
}
