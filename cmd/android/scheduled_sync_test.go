package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

func TestNextWindowRequiresAnUnfinishedSlotAndAPeer(t *testing.T) {
	s := replica.SyncSchedule{StartMinuteUTC: 15, EveryHours: 6, ListenMinutes: 10}
	cfg := replica.Config{SyncSchedule: s, Peers: []replica.Peer{{Name: "tablet"}}}
	start := time.Date(2026, 12, 9, 6, 15, 0, 0, time.UTC)
	now := start.Add(3 * time.Minute)
	next := start.Add(6 * time.Hour)
	check := func(at time.Time, skipped windowSlot, want time.Time) {
		t.Helper()
		if got := nextWindow(cfg, at, skipped); !got.Equal(want) {
			t.Fatalf("at %s: got %s, want %s", at, got, want)
		}
	}
	check(now, windowSlot{}, start)
	check(start.Add(10*time.Minute), windowSlot{}, next)
	check(now, windowSlot{s, start}, next)
	cfg.LastSyncSlot = start.Unix()
	check(now, windowSlot{}, next)
	cfg.SyncSchedule.Disabled = true
	check(now, windowSlot{}, time.Time{})
	cfg.SyncSchedule.Disabled = false
	cfg.Peers = nil
	check(now, windowSlot{}, time.Time{})
}

func TestDelayedEveningJobCannotConsumeMidnight(t *testing.T) {
	cfg := replica.Config{Peers: []replica.Peer{{Name: "phone"}}}
	midnight := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		now, due, armed time.Time
	}{
		{midnight.Add(-162 * time.Second), midnight, midnight},
		{midnight, midnight, midnight.Add(6 * time.Hour)},
		{midnight.Add(9 * time.Minute), midnight, midnight.Add(6 * time.Hour)},
		{midnight.Add(10 * time.Minute), midnight.Add(6 * time.Hour), midnight.Add(6 * time.Hour)},
		{midnight.Add(31 * time.Minute), midnight.Add(6 * time.Hour), midnight.Add(6 * time.Hour)},
		{midnight.Add(5*time.Hour + 26*time.Minute), midnight.Add(6 * time.Hour), midnight.Add(6 * time.Hour)},
	} {
		if got := nextWindow(cfg, tc.now, windowSlot{}); !got.Equal(tc.due) {
			t.Fatalf("at %v got %v want %v", tc.now, got, tc.due)
		}
		if got := futureWindow(cfg, tc.now); !got.Equal(tc.armed) {
			t.Fatalf("at %v armed %v want %v", tc.now, got, tc.armed)
		}
	}
	cfg.Peers = nil
	if !futureWindow(cfg, midnight).IsZero() {
		t.Fatal("armed empty peer list")
	}
}

func TestColdSyncWindowsTransferBeforeClosing(t *testing.T) {
	dir, volume := t.TempDir(), t.TempDir()
	catalog := filepath.Join(dir, "repositories")
	var c mobileCatalog
	j := &c.deviceLog
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func(name string) *replica.Repo {
		r, err := c.attach(catalog, "", filepath.Join(volume, name), j, replica.DefaultMIMERules)
		must(err)
		must(r.ConfigureSyncSchedule(replica.SyncSchedule{EveryHours: 1, ListenMinutes: 60}))
		return r
	}
	phone := open("phone")
	other := t.TempDir()
	var second mobileCatalog
	secondJournal := &second.deviceLog
	otherCatalog := filepath.Join(other, "repositories")
	must(second.ensureDeviceLocked(otherCatalog, secondJournal, false))
	pi, _ := c.device.Invitation()
	ti, _ := second.device.Invitation()
	must(c.device.Pair("tablet", ti))
	must(second.device.Pair("phone", pi))
	must(phone.Share(c.device.Peers()[0].ID, true))
	offers, err := second.device.Offers(t.Context(), phone.ID)
	must(err)
	if len(offers) != 1 {
		t.Fatal(offers)
	}
	tablet, err := second.attachShare(otherCatalog, "", filepath.Join(volume, "tablet"), secondJournal, &incomingShare{from: second.device.Peers()[0], offer: offers[0]})
	must(err)
	must(tablet.ConfigureSyncSchedule(replica.SyncSchedule{EveryHours: 1, ListenMinutes: 60}))
	peer := func(r *replica.Repo) replica.Peer {
		s, _ := r.Invitation()
		addr, _, ok := strings.Cut(s, "#")
		if !ok {
			t.Fatal("missing invitation")
		}
		return replica.Peer{Address: addr, ID: r.ID, Name: r.Config().Name}
	}
	p, q := peer(phone), peer(tablet)

	photo := bytes.Repeat([]byte("scheduled photo"), 45000)
	must(os.WriteFile(filepath.Join(phone.Folder, "photo.jpg"), photo, 0600))
	must(os.WriteFile(filepath.Join(phone.Folder, "note.txt"), []byte("published"), 0600))
	must(phone.StageAll())
	must(phone.CommitSync(nil))
	must(os.WriteFile(filepath.Join(phone.Folder, "draft.txt"), []byte("unpublished"), 0600))
	must(phone.StageAll())
	head, _ := phone.Heads()
	must(c.close(j))
	must(second.close(secondJournal))

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	run := func() {
		results := make(chan error, 2)
		for catalog, folder := range map[*mobileCatalog]string{&c: dir, &second: other} {
			go func() {
				results <- catalog.scheduledSyncs(ctx, folder, 0, func(next int64) error {
					if next <= time.Now().Unix() {
						return errors.New("successor is due already")
					}
					return nil
				})
			}()
		}
		for range 2 {
			must(<-results)
		}
	}
	run()
	b, err := os.ReadFile(filepath.Join(tablet.Folder, "photo.jpg"))
	must(err)
	if !bytes.Equal(b, photo) {
		t.Fatal("scheduled download ended before verification")
	}
	if _, err := os.Stat(filepath.Join(tablet.Folder, "draft.txt")); !os.IsNotExist(err) {
		t.Fatal("published local draft")
	}
	for _, peer := range []replica.Peer{p, q} {
		if conn, err := net.DialTimeout("tcp", peer.Address, time.Second); err == nil {
			conn.Close()
			t.Fatalf("left a listener on %s", peer.Address)
		}
	}
	run()
	// Reopen with an empty in-memory journal, as on the next Activity launch.
	log := new(replica.Journal)
	must(log.StartDisk(filepath.Join(dir, "logs")))
	must(log.RestoreHistory(phone.Root))
	otherLog := new(replica.Journal)
	must(otherLog.StartDisk(filepath.Join(other, "logs")))
	defer otherLog.CloseDisk()
	must(otherLog.RestoreHistory(tablet.Root))
	defer log.CloseDisk()
	events := log.Events(phone.Root, 2000)
	n := 0
	for _, e := range events {
		if strings.HasPrefix(e.Message, "Scheduled sync · ") && strings.Contains(e.Message, " · window ") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("want one visible window start after restart; got %d", n)
	}
	var received, applied bool
	for _, e := range otherLog.RecentEvents(tablet.Root) {
		received = received || strings.HasPrefix(e.Message, "Received HEAD "+head[:8]+" from ")
		applied = applied || e.Message == "Checkout complete · 2 changed paths · note.txt, photo.jpg · "+head[:8]
	}
	if !received || !applied {
		t.Fatal("missing received HEAD or file summary in recent events", received, applied)
	}
	repos, _, err := c.openForegroundLocked(catalog, log)
	must(err)
	defer c.close(log)
	others, _, err := second.openForegroundLocked(otherCatalog, otherLog)
	must(err)
	defer second.close(otherLog)
	if len(repos) != 1 || len(others) != 1 {
		t.Fatal("missing registration")
	}
	repos[tablet.Root] = others[tablet.Root]
	for _, r := range repos {
		h, o := r.Heads()
		if h != head || o != head || len(r.Config().Session) != 0 || r.Config().LastSyncSlot == 0 {
			t.Fatal("scheduled sync changed manual selection or missed checkpoint", h, o)
		}
	}
	if repos[phone.Root].StagedCount() != 1 {
		t.Fatal("lost staged draft")
	}
}

func TestOpenAppDuringListeningWindow(t *testing.T) {
	dir := t.TempDir()
	catalog := filepath.Join(dir, "repositories")
	var c mobileCatalog
	j := &c.deviceLog
	r, err := c.attach(catalog, "", filepath.Join(t.TempDir(), "photos"), j, replica.DefaultMIMERules)
	if err != nil {
		t.Fatal(err)
	}
	timing := replica.SyncSchedule{EveryHours: 1, ListenMinutes: 60}
	if err := r.ConfigureSyncSchedule(timing); err != nil {
		t.Fatal(err)
	}
	if err := c.device.Pair("offline", "127.0.0.1:1#"+strings.Repeat("3", 64)); err != nil {
		t.Fatal(err)
	}
	if err := r.Share(strings.Repeat("3", 64), true); err != nil {
		t.Fatal(err)
	}
	if err := c.close(j); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	j.SetNotify(func() {
		recent := j.Events(r.Root, 1)
		if len(recent) == 0 || !strings.HasPrefix(recent[0].Message, "Scheduled sync · ") {
			return
		}
		select {
		case started <- struct{}{}:
		default:
		}
	})
	defer j.SetNotify(nil)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.scheduledSyncs(ctx, dir, 0, func(int64) error { return nil }) }()
	select {
	case <-ctx.Done():
		t.Fatal("window did not open")
	case <-started:
	}
	c.mu.Lock()
	c.journal = j
	active, _, err := c.openForegroundLocked(catalog, j)
	w := c.windows[r.Root]
	c.mu.Unlock()
	if err != nil || w == nil || active[r.Root] != w.repo {
		t.Fatal("did not share the background listener", err)
	}
	defer c.close(j)
	timing.Disabled = true
	if err := w.repo.ConfigureSyncSchedule(timing); err != nil {
		t.Fatal(err)
	}
	c.cancelChangedWindows()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, _ := w.repo.Invitation(); got == "" {
		t.Fatal("ending the job closed the Activity's listener")
	}
	if !slices.Equal(w.repo.Config().Peers, r.Config().Peers) {
		t.Fatal("lost peers")
	}
}

// An interrupted worker must leave a successor even if it never gets to
// FinishSyncWindow. Two repository schedules share one Android alarm.
func TestArmBeforeDiscoverySurvivesInterruption(t *testing.T) {
	dir := t.TempDir()
	catalog := filepath.Join(dir, "repositories")
	var c mobileCatalog
	journal := &c.deviceLog
	require := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	start := now.Truncate(time.Minute)
	next := start.Add(15 * time.Minute)
	var first *replica.Repo
	id := strings.Repeat("3", 64)
	for i, at := range []time.Time{start, next} {
		r, err := c.attach(catalog, "", filepath.Join(t.TempDir(), "photos"), journal, replica.DefaultMIMERules)
		require(err)
		if i == 0 {
			first = r
			require(c.device.Pair("offline", "127.0.0.1:1#"+id))
		}
		require(r.Share(id, true))
		require(r.ConfigureSyncSchedule(replica.SyncSchedule{StartMinuteUTC: at.Hour()*60 + at.Minute(), EveryHours: 6, ListenMinutes: 10}))
	}
	require(c.close(journal))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var armed []int64
	journal.SetNotify(func() {
		events := journal.Events(first.Root, 1)
		if len(events) > 0 && strings.HasPrefix(events[0].Message, "Scheduled sync · photos · window") {
			cancel()
		}
	})
	defer journal.SetNotify(nil)
	err := c.scheduledSyncs(ctx, dir, start.Unix(), func(due int64) error {
		if c.device != nil {
			return errors.New("opened listener before registering next alarm")
		}
		armed = append(armed, due)
		return nil
	})
	if !errors.Is(err, context.Canceled) || !slices.Equal(armed, []int64{next.Unix()}) {
		t.Fatalf("after stop: %v, successor %v", err, armed)
	}
	if c.device != nil || c.wakeChanged != nil || len(c.windows) != 0 {
		t.Fatal("listener survived interruption")
	}
	regs, _, err := replica.ReadRegistrations(catalog)
	require(err)
	if regs[first.Root].LastSyncSlot != 0 {
		t.Fatal("marked interrupted window complete")
	}
}
