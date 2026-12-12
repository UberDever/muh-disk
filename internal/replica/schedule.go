package replica

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// SyncSchedule belongs to this device's registration for a repository. StartMinuteUTC
// is the minute since midnight on 1970-01-01 UTC from which intervals are counted.
type SyncSchedule struct {
	StartMinuteUTC int
	EveryHours     int
	ListenMinutes  int
	Disabled       bool `json:",omitempty"`
}

// SyncTiming gives registrations created before scheduled sync the same UTC
// windows as newly paired devices. A repo needs at least one peer to use them.
func (c Config) SyncTiming() SyncSchedule {
	s := c.SyncSchedule
	defaults := SyncSchedule{EveryHours: 6, ListenMinutes: 10}
	if s == (SyncSchedule{}) {
		return defaults
	}
	if s.validate() != nil {
		defaults.Disabled = true
		return defaults
	}
	return s
}

const maxSyncHours = int(math.MaxInt64 / int64(time.Hour))

func (s SyncSchedule) validate() error {
	if s.StartMinuteUTC < 0 || s.StartMinuteUTC >= 24*60 {
		return errors.New("enter a UTC start time between 00:00 and 23:59")
	}
	if s.EveryHours < 1 || s.EveryHours > maxSyncHours {
		return fmt.Errorf("enter a wake interval between 1 and %d hours", maxSyncHours)
	}
	if s.ListenMinutes < 1 || s.ListenMinutes > s.EveryHours*60 {
		return errors.New("enter at least one listen minute, up to the wake interval")
	}
	return nil
}

// Period is the time between consecutive starts of this schedule.
func (s SyncSchedule) Period() time.Duration {
	return time.Duration(s.EveryHours) * time.Hour
}

// Window returns the most recent UTC start at or before now and its exclusive
// end. Intervals run continuously across midnights and daylight-saving changes.
// Disabled or invalid schedules have no window.
func (s SyncSchedule) Window(now time.Time) (start, end time.Time) {
	if s.Disabled || s.validate() != nil {
		return time.Time{}, time.Time{}
	}
	period := int64(s.Period() / time.Second)
	seconds := now.Unix()
	offset := (seconds - int64(s.StartMinuteUTC)*60) % period
	if offset < 0 {
		offset += period
	}
	start = time.Unix(seconds-offset, 0).UTC()
	return start, start.Add(time.Duration(s.ListenMinutes) * time.Minute)
}

func (r *Repo) ConfigureSyncSchedule(s SyncSchedule) error {
	if err := s.validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.cfg
	if c.SyncTiming() != s {
		c.LastSyncSlot = 0
	}
	c.SyncSchedule = s
	if err := r.saveCfg(c); err != nil {
		return err
	}
	if s.Disabled {
		r.event("result", "Disabled scheduled sync on this device")
	} else {
		r.event("result", fmt.Sprintf("Saved sync schedule · %02d:%02d UTC, every %dh, listen %dm", s.StartMinuteUTC/60, s.StartMinuteUTC%60, s.EveryHours, s.ListenMinutes))
	}
	return nil
}

// FinishSyncWindow records a completed slot if its schedule still matches.
// An interrupted job can resume an unfinished slot while the window is open.
func (r *Repo) FinishSyncWindow(start time.Time, expected SyncSchedule) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.cfg
	if expected.Disabled || len(c.Peers) == 0 || c.SyncTiming() != expected || c.LastSyncSlot >= start.Unix() {
		return false, nil
	}
	if slot, _ := expected.Window(start); !slot.Equal(start) {
		return false, nil
	}
	c.LastSyncSlot = start.Unix()
	if err := r.saveCfg(c); err != nil {
		return false, err
	}
	return true, nil
}
