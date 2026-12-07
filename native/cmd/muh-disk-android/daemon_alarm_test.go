package main

import (
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/engine"
)

func TestDeviceWakeForEarliestRepositorySchedule(t *testing.T) {
	zone := time.FixedZone("Device", 3*3600)
	now := time.Date(2026, 12, 7, 17, 0, 0, 0, zone)
	if got := nextDaemonAlarm(now, nil); !got.IsZero() {
		t.Fatalf("no schedules, got alarm %v", got)
	}
	schedules := []engine.ScheduleStatus{
		{At: "18:00", NextDay: "2026-12-08"},
		{At: "17:03", NextDay: "2026-12-07"},
		{At: "16:00", NextDay: "2026-12-07"},
	}
	if got := nextDaemonAlarm(now, schedules); !got.Equal(now.Add(3 * time.Minute)) {
		t.Fatalf("earliest upcoming schedule: %v", got)
	}
	if got := nextDaemonAlarm(now, schedules[2:]); !got.Equal(now.Add(15 * time.Minute)) {
		t.Fatalf("overdue schedule retry: %v", got)
	}
}

func TestDeviceWakeForLateSameSlotPublication(t *testing.T) {
	now := time.Date(2026, 12, 8, 21, 33, 0, 0, time.FixedZone("Device", 3*3600))
	finishing := []engine.ScheduleStatus{{At: "21:30", NextDay: "2026-12-09", Finishing: true}}
	if got := nextDaemonAlarm(now, finishing); !got.Equal(now.Add(15 * time.Minute)) {
		t.Fatalf("same-slot follow-up must wake before tomorrow: %v", got)
	}
	finishing[0].Finishing = false
	tomorrow := now.AddDate(0, 0, 1).Add(-3 * time.Minute)
	if got := nextDaemonAlarm(now, finishing); !got.Equal(tomorrow) {
		t.Fatalf("completed follow-up must return to the daily schedule: %v", got)
	}
}
