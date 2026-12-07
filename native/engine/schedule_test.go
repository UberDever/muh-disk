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
	if s.NextDay != "2026-12-09" || s.due(now) || s.due(now.AddDate(0, 0, 1).Add(-2*time.Minute)) || !s.due(now.AddDate(0, 0, 1).Add(-time.Minute)) {
		t.Fatalf("wrong first due date %+v", s)
	}
	write := filepath.Join(a.root, "new.txt")
	if err := os.WriteFile(write, []byte("offline"), 0600); err != nil {
		t.Fatal(err)
	}
	later := now.AddDate(0, 0, 2).Add(-12 * time.Hour)
	if err := a.RunScheduled(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	state := a.view().Schedule
	if state.State != "Waiting" || state.LastRun != "" || state.NextDay != s.NextDay {
		t.Fatalf("lost offline due date %+v", state)
	}
	if h, err := gitstore.Head(a.root); err != nil || h != "" {
		t.Fatalf("committed without a peer %s %v", h, err)
	}
	reopened, err := Open(a.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if st := reopened.view().Schedule; st != state || !st.due(later) {
		t.Fatal(st)
	}
	retentionCommand(t, reopened, "schedule", "off")
	if err := reopened.RunScheduled(t.Context(), later); err != nil || reopened.view().Schedule.due(later) {
		t.Fatal(err)
	}
}

func TestAutomaticUpdateAddsAndDownloadsWithReachablePeers(t *testing.T) {
	a, b := retentionPair(t)
	startServer(t, a, t.Context())
	startServer(t, b, t.Context())
	clock := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	set := func(e *Engine) {
		e.SetScheduleClock(func() time.Time { return clock })
		retentionCommand(t, e, "schedule", "set", "12:00")
	}
	write := func(e *Engine, name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(e.root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(e *Engine, when time.Time) {
		t.Helper()
		if err := e.RunScheduled(t.Context(), when); err != nil {
			t.Fatal(err)
		}
		if s := e.view().Schedule; s.State != "Completed" {
			t.Fatalf("schedule did not complete: %+v", s)
		}
	}
	set(a)
	set(b)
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
	if err := os.Remove(filepath.Join(b.root, "picture.jpg")); err != nil {
		t.Fatal(err)
	}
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
	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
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
	a, b := retentionPair(t)
	startServer(t, a, t.Context())
	startServer(t, b, t.Context())
	clock := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	for _, e := range []*Engine{a, b} {
		e.SetScheduleClock(func() time.Time { return clock })
		retentionCommand(t, e, "schedule", "set", "12:00")
	}
	write := func(e *Engine, p, raw string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(e.root, p), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(a, "base.txt", "original")
	if err := a.RunScheduled(t.Context(), clock); err != nil {
		t.Fatal(err)
	}
	if err := b.RunScheduled(t.Context(), clock); err != nil {
		t.Fatal(err)
	}
	// User explicitly commits both a change and a new file on the peer.
	write(a, "base.txt", "changed on peer")
	write(a, "new-both.txt", "peer copy")
	write(a, "peer-only.txt", "from peer")
	for _, name := range []string{"base.txt", "new-both.txt", "peer-only.txt"} {
		if err := gitstore.Stage(a.root, []string{name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := gitstore.Commit(a.root, "reviewed on peer"); err != nil {
		t.Fatal(err)
	}
	retentionCommand(t, a, "repo", "push")
	write(b, "base.txt", "local edit")
	write(b, "new-both.txt", "my unreviewed copy")
	write(b, "local-only.txt", "from here")
	if err := b.RunScheduled(t.Context(), clock.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if s := b.ScheduleStatus(); s.State != "Completed" || !strings.Contains(s.Detail, "manual review") {
		t.Fatalf("missing dispute: %+v", s)
	}
	original(t, b, "base.txt", []byte("local edit"))
	original(t, b, "new-both.txt", []byte("my unreviewed copy"))
	original(t, b, "peer-only.txt", []byte("from peer"))
	// Inspect the exact Git tree published by b in a clean worktree.
	observer := testRepo(t, "observer")
	var pack bytes.Buffer
	if err := gitstore.Export(b.root, &pack); err != nil {
		t.Fatal(err)
	}
	tip := b.view().Published.Commit
	if err := gitstore.Integrate(observer.root, b.node.ID(), tip, &pack); err != nil {
		t.Fatal(err)
	}
	original(t, observer, "base.txt", []byte("original"))
	original(t, observer, "new-both.txt", nil)
	original(t, observer, "peer-only.txt", []byte("from peer"))
	original(t, observer, "local-only.txt", []byte("from here"))
}

func TestSameTimeSchedulesFinishLatePeerPublication(t *testing.T) {
	a, b := retentionPair(t)
	startServer(t, a, t.Context())
	startServer(t, b, t.Context())
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	for _, e := range []*Engine{a, b} {
		e.SetScheduleClock(func() time.Time { return at })
		retentionCommand(t, e, "schedule", "set", "12:00")
	}
	write := func(e *Engine, p, raw string) {
		if err := os.WriteFile(filepath.Join(e.root, p), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(a, "from-desktop.txt", "desktop")
	write(b, "from-phone.txt", "phone")
	write(b, "photo.jpg", "\xff\xd8\xff\xe0\x00\x10test")
	if err := a.RunScheduled(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	// The phone finishes its daily scan after the desktop is already done.
	write(a, "after-cutoff.txt", "tomorrow")
	wake := make(chan struct{}, 1)
	a.SetScheduleWake(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	if err := b.RunScheduled(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("durable late publication did not wake the receiver")
	}
	if !a.ScheduleStatus().Finishing || !a.view().hasSameSlotWork() {
		t.Fatal("late publication did not wake completed schedule")
	}
	if err := a.RunScheduled(t.Context(), at.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	original(t, a, "from-phone.txt", []byte("phone"))
	original(t, a, "photo.jpg", []byte("\xff\xd8\xff\xe0\x00\x10test"))
	original(t, b, "from-desktop.txt", []byte("desktop"))
	tracked, err := gitstore.Tracked(a.root)
	if err != nil {
		t.Fatal(err)
	}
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
