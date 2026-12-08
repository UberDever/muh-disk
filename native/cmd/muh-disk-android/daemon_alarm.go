package main

import (
	"time"

	"github.com/UberDever/muh-disk/native/engine"
)

// A single inexact OS alarm covers every folder, even when the CPU sleeps.
// A due schedule that is waiting for its peer can also wake on a LAN change.
func nextDaemonAlarm(now time.Time, schedules []engine.ScheduleStatus) time.Time {
	var next time.Time
	for _, s := range schedules {
		if s.At == "" {
			continue
		}
		due, err := time.ParseInLocation("2006-01-02 15:04", s.NextDay+" "+s.At, now.Location())
		retry := now.Add(15 * time.Minute)
		if err != nil || !due.After(now) || (s.Finishing && retry.Before(due)) {
			due = retry
		}
		if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	return next
}

// Zero means the daemon has no work to revisit.
func sooner(a, b time.Duration) time.Duration {
	if a == 0 || (b > 0 && b < a) {
		return b
	}
	return a
}
