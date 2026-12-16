//go:build android

package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

func (p *panel) openSyncSchedule(r *replica.Repo) {
	s := r.Config().SyncTiming()
	p.syncStart.SetText(fmt.Sprintf("%02d:%02d", s.StartMinuteUTC/60, s.StartMinuteUTC%60))
	p.syncHours.SetText(strconv.Itoa(s.EveryHours))
	p.syncMinutes.SetText(strconv.Itoa(s.ListenMinutes))
	p.goTo("Sync schedule")
}

func (p *panel) syncScheduleRows(r *replica.Repo) {
	cfg := r.Config()
	s := cfg.SyncTiming()
	switch {
	case s.Disabled:
		p.label("Scheduled sync is off for this repository on this device.")
	case len(cfg.Peers) == 0:
		p.label("Pair a peer to start scheduled sync for this repository on this device.")
	default:
		now := time.Now()
		due := nextWindow(cfg, now, windowSlot{})
		const utcDate = "2 Jan 2006, 15:04 UTC"
		if due.After(now) {
			p.label("Next sync window starts " + due.Format(utcDate))
		} else {
			_, end := s.Window(now)
			p.label("Scheduled window ends " + end.Format(utcDate))
		}
	}
	p.label("Use the same UTC settings on paired devices. Allow exact alarms in Grant permissions. A temporary service runs during sync. Android can still delay a wake.")
	p.label("Start UTC (HH:MM)")
	p.input(&p.syncStart, "00:00")
	p.label("Wake every (hours)")
	p.input(&p.syncHours, "6")
	p.label("Listen for (minutes)")
	p.input(&p.syncMinutes, "10")
	if h, err := strconv.Atoi(strings.TrimSpace(p.syncHours.Text())); err == nil && h > 0 && 24%h != 0 {
		p.label("This interval counts from the selected time on 1 Jan 1970 UTC and continues across dates.")
	}
	saveLabel := "Save schedule"
	if s.Disabled {
		saveLabel = "Save and enable schedule"
	}
	p.primary("save-sync-schedule", saveLabel, saveVisual, func() {
		clock := strings.TrimSpace(p.syncStart.Text())
		start, err := time.Parse("15:04", clock)
		if err != nil || len(clock) != len("15:04") {
			p.log("error", "Enter a UTC start time in HH:MM, from 00:00 to 23:59")
			return
		}
		hours, err := strconv.Atoi(strings.TrimSpace(p.syncHours.Text()))
		if err != nil {
			p.log("error", "Enter the wake interval in whole hours")
			return
		}
		minutes, err := strconv.Atoi(strings.TrimSpace(p.syncMinutes.Text()))
		if err != nil {
			p.log("error", "Enter the listen duration in whole minutes")
			return
		}
		p.saveSyncSchedule(r, replica.SyncSchedule{
			StartMinuteUTC: start.Hour()*60 + start.Minute(),
			EveryHours:     hours,
			ListenMinutes:  minutes,
		})
	})
	if !s.Disabled {
		p.addButton("disable-sync-schedule", "Disable schedule", func() {
			s.Disabled = true
			p.saveSyncSchedule(r, s)
		})
	}
}

func (p *panel) saveSyncSchedule(r *replica.Repo, s replica.SyncSchedule) {
	p.action(func() error {
		if err := r.ConfigureSyncSchedule(s); err != nil {
			return err
		}
		return updateSyncJob()
	})
}
