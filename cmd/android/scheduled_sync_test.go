package main

import (
	"bytes"
	"context"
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

func TestDelayedWakeCoalescesMissedSlots(t *testing.T) {
	s := replica.SyncSchedule{EveryHours: 3, ListenMinutes: 10}
	cfg := replica.Config{SyncSchedule: s, Peers: []replica.Peer{{Name: "tablet"}}}
	now := time.Date(2026, 12, 12, 4, 21, 44, 0, time.UTC)
	start, _ := s.Window(now)
	due := start.Add(-s.Period()).Unix()
	if !lateWindow(cfg, now, due, windowSlot{}) || lateWindow(cfg, now, 0, windowSlot{}) ||
		lateWindow(cfg, now, due, windowSlot{s, start}) {
		t.Fatal("late wake should run once, only for a scheduled delivery")
	}
	cfg.LastSyncSlot = start.Unix()
	if lateWindow(cfg, now, due, windowSlot{}) {
		t.Fatal("replayed completed slot")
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
	phone, tablet := open("phone"), open("tablet")
	peer := func(r *replica.Repo) replica.Peer {
		s, _ := r.Invitation()
		addr, _, ok := strings.Cut(s, "#")
		if !ok {
			t.Fatal("missing invitation")
		}
		return replica.Peer{Address: addr, ID: r.ID, Name: r.Config().Name}
	}
	p, q := peer(phone), peer(tablet)
	must(phone.Peer(q, false))
	must(tablet.Peer(p, false))
	photo := bytes.Repeat([]byte("scheduled photo"), 45000)
	must(os.WriteFile(filepath.Join(phone.Folder, "photo.jpg"), photo, 0600))
	must(os.WriteFile(filepath.Join(phone.Folder, "note.txt"), []byte("published"), 0600))
	must(phone.StageAll())
	must(phone.CommitSync(nil))
	must(os.WriteFile(filepath.Join(phone.Folder, "draft.txt"), []byte("unpublished"), 0600))
	must(phone.StageAll())
	head, _ := phone.Heads()
	must(c.close(j))

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	run := func() {
		must(c.scheduledSyncs(ctx, dir, 0, func(next int64) error {
			if next <= time.Now().Unix() {
				t.Fatalf("successor is due already: %d", next)
			}
			return nil
		}))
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
	must(log.RestoreHistory(tablet.Root))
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
	for _, e := range log.RecentEvents(tablet.Root) {
		received = received || strings.HasPrefix(e.Message, "Received HEAD "+head[:8]+" from ")
		applied = applied || e.Message == "Checkout complete · 2 changed paths · note.txt, photo.jpg · "+head[:8]
	}
	if !received || !applied {
		t.Fatal("missing received HEAD or file summary in recent events", received, applied)
	}
	repos, _, err := replica.OpenRegistered(catalog, log)
	must(err)
	for _, r := range repos {
		defer r.Close()
	}
	if len(repos) != 2 {
		t.Fatal("missing registration")
	}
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
	if err := r.Peer(replica.Peer{Address: "127.0.0.1:1", ID: strings.Repeat("3", 64), Name: "offline"}, false); err != nil {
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
