package replica

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSyncScheduleUTCWindows(t *testing.T) {
	defaults := Config{}.SyncTiming()
	if defaults != (SyncSchedule{EveryHours: 6, ListenMinutes: 10}) {
		t.Fatal("unexpected schedule for a registration without settings", defaults)
	}
	shift := SyncSchedule{StartMinuteUTC: 2*60 + 15, EveryHours: 7, ListenMinutes: 90}
	for _, tt := range []struct {
		name       string
		schedule   SyncSchedule
		now, start string
		end, next  string
		inside     bool
	}{
		{"default midnight", defaults, "2026-04-04T20:00:00-04:00", "2026-04-05T00:00:00Z", "2026-04-05T00:10:00Z", "2026-04-05T06:00:00Z", true},
		{"03:27 UTC listener event", defaults, "2026-12-10T03:27:03Z", "2026-12-10T00:00:00Z", "2026-12-10T00:10:00Z", "2026-12-10T06:00:00Z", false},
		{"09:00 on the UTC+3 clock", defaults, "2026-12-10T09:00:07+03:00", "2026-12-10T06:00:00Z", "2026-12-10T06:10:00Z", "2026-12-10T12:00:00Z", true},
		{"exclusive end", defaults, "2026-04-05T00:10:00Z", "2026-04-05T00:00:00Z", "2026-04-05T00:10:00Z", "2026-04-05T06:00:00Z", false},
		{"before US clock change", defaults, "2026-03-08T01:59:59-05:00", "2026-03-08T06:00:00Z", "2026-03-08T06:10:00Z", "2026-03-08T12:00:00Z", false},
		{"after US clock change", defaults, "2026-03-08T03:00:00-04:00", "2026-03-08T06:00:00Z", "2026-03-08T06:10:00Z", "2026-03-08T12:00:00Z", false},
		{"before first anchor", shift, "1970-01-01T00:00:00Z", "1969-12-31T19:15:00Z", "1969-12-31T20:45:00Z", "1970-01-01T02:15:00Z", false},
		{"window crosses midnight", shift, "1970-01-02T00:44:59.999Z", "1970-01-01T23:15:00Z", "1970-01-02T00:45:00Z", "1970-01-02T06:15:00Z", true},
		{"continuous seven hours", shift, "1970-01-02T06:15:00Z", "1970-01-02T06:15:00Z", "1970-01-02T07:45:00Z", "1970-01-02T13:15:00Z", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tt.now)
			must(t, err)
			start, end := tt.schedule.Window(now)
			next := start.Add(tt.schedule.Period())
			if start.Format(time.RFC3339) != tt.start || end.Format(time.RFC3339) != tt.end || next.Format(time.RFC3339) != tt.next {
				t.Fatalf("got %s to %s, next %s", start, end, next)
			}
			if start.Location() != time.UTC || start.After(now) || now.Before(end) != tt.inside {
				t.Fatalf("misplaced UTC window around %s", now)
			}
		})
	}
}

func TestSyncScheduleValidation(t *testing.T) {
	for _, s := range []SyncSchedule{
		{StartMinuteUTC: -1, EveryHours: 1, ListenMinutes: 1},
		{StartMinuteUTC: 24 * 60, EveryHours: 1, ListenMinutes: 1},
		{EveryHours: 0, ListenMinutes: 1},
		{EveryHours: -1, ListenMinutes: 1},
		{EveryHours: maxSyncHours + 1, ListenMinutes: 1},
		{EveryHours: 1, ListenMinutes: 0},
		{EveryHours: 1, ListenMinutes: 61},
	} {
		if s.validate() == nil || !(Config{SyncSchedule: s}).SyncTiming().Disabled {
			t.Errorf("accepted invalid persisted timing %+v", s)
		}
	}
	longest := SyncSchedule{StartMinuteUTC: 23*60 + 59, EveryHours: maxSyncHours, ListenMinutes: maxSyncHours * 60}
	must(t, longest.validate())
	start, end := longest.Window(time.Now())
	if longest.Period() <= 0 || end.Sub(start) != longest.Period() {
		t.Fatal("duration overflow at the largest interval")
	}
}

func TestFinishSyncWindowPersistsOnlyTheCurrentSchedule(t *testing.T) {
	r := openTest(t, "phone")
	s := r.Config().SyncTiming()
	start := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	finish := func(start time.Time, s SyncSchedule, want bool) {
		t.Helper()
		got, err := r.FinishSyncWindow(start, s)
		must(t, err)
		if got != want {
			t.Fatalf("finish %s on %+v: got %t, want %t", start, s, got, want)
		}
	}
	finish(start, s, false)
	must(t, r.Peer(Peer{ID: strings.Repeat("a", 64), Address: "127.0.0.1:8080", Name: "tablet"}, false))
	finish(start.Add(time.Second), s, false)
	var accepted atomic.Int32
	var deliveries sync.WaitGroup
	for range 4 {
		deliveries.Go(func() {
			ok, err := r.FinishSyncWindow(start, s)
			if err != nil {
				t.Error(err)
			}
			if ok {
				accepted.Add(1)
			}
		})
	}
	deliveries.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("%d deliveries marked the same slot complete", accepted.Load())
	}
	// Saving the displayed defaults preserves the completed slot.
	must(t, r.ConfigureSyncSchedule(s))
	finish(start, s, false)
	finish(start.Add(-s.Period()), s, false)
	state, err := readRegistration(r.Root)
	must(t, err)
	if state.LastSyncSlot != start.Unix() || state.SyncTiming() != s {
		t.Fatal("the saved registration did not preserve the completed slot")
	}
	short := s
	short.ListenMinutes--
	must(t, r.ConfigureSyncSchedule(short))
	finish(start, s, false)
	finish(start, short, true)
	off := short
	off.Disabled = true
	must(t, r.ConfigureSyncSchedule(off))
	finish(start, short, false)
	finish(start, off, false)
	state, err = readRegistration(r.Root)
	must(t, err)
	if state.SyncTiming() != off || state.LastSyncSlot != 0 {
		t.Fatal("schedule change did not preserve Off and reset the marker")
	}
}
