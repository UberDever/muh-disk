package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gioui.org/app"
	"gioui.org/layout"
	"gioui.org/op"
)

// The Android service can cold-start Go before an Activity exists. Its engines
// belong to the process; a window only subscribes to redraws while attached.
var deviceRepos = repoRuntime{
	paused:       true,
	clock:        androidLocalNow,
	scheduleWake: func() { _ = daemonWake() },
	service:      serviceGroup{begin: beginService, end: finishService},
}
var deviceWindow atomic.Pointer[app.Window]

func notifyDeviceUI() {
	if window := deviceWindow.Load(); window != nil {
		window.Invalidate()
	}
}
func (p *panel) repos() *repoRuntime {
	if p.runtime != nil {
		return p.runtime
	}
	return &deviceRepos
}

func runDaemonCycle(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	enrolled := func() ([]string, error) {
		list, err := readPlaces()
		return list.Folders, err
	}
	schedules, retry, err := deviceRepos.cycle(ctx, enrolled, androidLocalNow(), scheduledLANContext, notifyDeviceUI)
	if ctx.Err() == nil {
		if err != nil {
			// Retry an unreadable dashboard without waking a sleeping device.
			retry = 15 * time.Minute
		}
		err = errors.Join(err, setDaemonTimers(nextDaemonAlarm(androidLocalNow(), schedules), retry))
		recordDaemonIssue(err)
	}
}

var daemonIssue struct {
	sync.Mutex
	err error
}

func recordDaemonIssue(err error) {
	daemonIssue.Lock()
	if err != nil && (daemonIssue.err == nil || err.Error() != daemonIssue.err.Error()) {
		deviceRepos.events.add("", logError, err.Error())
	}
	daemonIssue.err = err
	daemonIssue.Unlock()
	notifyDeviceUI()
}
func daemonEnded() {
	deviceRepos.suspend()
	notifyDeviceUI()
}

func (p *panel) daemonControls(g layout.Context) {
	now := time.Now()
	if !now.Before(p.daemonNext) {
		state, err := daemonState()
		p.daemonStatus, p.daemonDetail = state, ""
		daemonIssue.Lock()
		if err == nil && state == "running" {
			err = daemonIssue.err
		}
		daemonIssue.Unlock()
		if err != nil {
			p.daemonDetail = err.Error()
		}
		if state == "running" || state == "starting" {
			allowed, checkErr := daemonNotificationsEnabled()
			p.notificationsBlocked = checkErr == nil && !allowed
		} else {
			p.notificationsBlocked = false
		}
		p.daemonNext = now.Add(3 * time.Second)
	}
	g.Execute(op.InvalidateCmd{At: p.daemonNext})
	var status, action string
	enable := false
	switch p.daemonStatus {
	case "running":
		status, action = "Daemon running", "Stop daemon"
	case "starting":
		status, action = "Daemon starting…", "Stop daemon"
	case "stopped":
		status, action, enable = "Daemon stopped", "Start daemon", true
	default:
		status, action, enable = "Daemon inactive", "Start daemon", true
	}
	p.note(status)
	if p.daemonDetail != "" {
		p.label(p.daemonDetail, 14, errorColor, 0)
	}
	if p.notificationsBlocked {
		p.note("Android is hiding the daemon notification.")
	}
	if p.daemonStatus == "running" || p.daemonStatus == "starting" {
		label := "Daemon notification settings"
		if p.notificationsBlocked {
			label = "Enable daemon notifications"
		}
		p.button(g, "notify-daemon", label, false, p.view != 0, func() {
			if err := notificationSettings(p.view); err != nil {
				p.feedback(err.Error(), true)
			}
			p.daemonNext = time.Time{}
		})
	}
	p.button(g, "toggle-daemon", action, false, p.busy == "", func() {
		if err := daemonSetEnabled(enable); err != nil {
			p.feedback(err.Error(), true)
		} else {
			p.feedback(action+" requested", false)
		}
		p.daemonNext = time.Time{}
	})
}

func (p *panel) scheduleControls(g layout.Context) {
	p.heading("Daily schedule")
	p.note("With a paired device on Wi-Fi or Ethernet, the daemon commits new files, syncs metadata and receives missing files.")
	schedule := p.state.Schedule
	if schedule.At == "" {
		p.note("Off")
	} else {
		status := "Daily at " + schedule.At + " local time"
		if schedule.State != "" {
			status += " · " + schedule.State
		}
		p.note(status)
		if schedule.NextDay != "" {
			p.note("Scheduled for " + schedule.NextDay + " at " + schedule.At)
		}
		if schedule.LastRun != "" {
			stamp := schedule.LastRun
			if last, err := time.Parse(time.RFC3339, stamp); err == nil {
				stamp = last.Format("2 Jan 2006, 15:04 -07:00")
			}
			p.note("Last run · " + stamp)
		}
		if schedule.Detail != "" {
			p.note(schedule.Detail)
		}
	}
	p.field("Local time (24 hour)", "03:00", &p.scheduleTime)
	p.button(g, "save-schedule", "Save schedule", true, p.busy == "", func() {
		value := strings.TrimSpace(p.scheduleTime.Text())
		at, err := time.Parse("15:04", value)
		if err != nil || value != at.Format("15:04") {
			p.feedback("Enter a 24-hour time such as 03:00.", true)
			return
		}
		p.run("Saving schedule…", false, "schedule", "set", value)
	})
	if schedule.At != "" {
		p.act(g, "disable-schedule", "Turn off schedule", false, false, "schedule", "off")
	}
	if schedule.At != "" {
		p.note("Android may defer a wakeup while the device sleeps. The daemon catches up when a peer is reachable.")
	}
}
