package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

type windowSlot struct {
	timing replica.SyncSchedule
	start  time.Time
}

type syncWindow struct {
	windowSlot
	repo   *replica.Repo
	peers  []replica.Peer
	cancel context.CancelFunc
}

// Use the original slot as the due time even when Android starts us late.
// Missed or completed slots always lead to the next UTC boundary.
func nextWindow(cfg replica.Config, now time.Time, skipped windowSlot) time.Time {
	s := cfg.SyncTiming()
	if s.Disabled || len(cfg.Peers) == 0 {
		return time.Time{}
	}
	start, end := s.Window(now)
	if cfg.LastSyncSlot >= start.Unix() {
		last, _ := s.Window(time.Unix(cfg.LastSyncSlot, 0))
		return last.Add(s.Period())
	}
	if !now.Before(end) || (skipped.timing == s && skipped.start.Equal(start)) {
		return start.Add(s.Period())
	}
	return start
}

// Arm the next UTC boundary before opening any repositories. A late start
// can use the remainder of a window, but cannot move its end into a later slot.
func futureWindow(cfg replica.Config, now time.Time) time.Time {
	next := nextWindow(cfg, now, windowSlot{})
	if !next.IsZero() && !next.After(now) {
		return next.Add(cfg.SyncTiming().Period())
	}
	return next
}

func earlierDue(next int64, due time.Time) int64 {
	if !due.IsZero() && (next < 0 || due.Unix() < next) {
		return due.Unix()
	}
	return next
}

func nextSyncTime(dir string, now time.Time) (int64, error) {
	attached, _, err := replica.ReadRegistrations(dir)
	if err != nil {
		return -1, err
	}
	next := int64(-1)
	for _, cfg := range attached {
		next = earlierDue(next, nextWindow(cfg, now, windowSlot{}))
	}
	return next, nil
}

func (c *mobileCatalog) signalWindowsLocked() {
	select {
	case c.wakeChanged <- struct{}{}:
	default:
	}
}

func (c *mobileCatalog) cancelChangedWindows() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.windows {
		cfg := w.repo.Config()
		if cfg.SyncTiming() != w.timing || !slices.Equal(cfg.Peers, w.peers) {
			w.cancel()
		}
	}
	c.signalWindowsLocked()
}

func syncRequestMessage(next int64) string {
	if next < 0 {
		return "Android sync scheduler · no next window requested"
	}
	return "Android sync scheduler · requested " + time.Unix(next, 0).UTC().Format(time.RFC3339)
}

func (c *mobileCatalog) scheduledSyncs(parent context.Context, dataDir string, due int64, schedule func(int64) error, diagnostics ...string) (err error) {
	c.mu.Lock()
	if c.wakeChanged != nil {
		c.signalWindowsLocked()
		c.mu.Unlock()
		return nil
	}
	journal := c.journal
	if journal == nil {
		journal = &c.deviceLog
	}
	if err := journal.StartDisk(filepath.Join(dataDir, "logs")); err != nil {
		c.mu.Unlock()
		return err
	}
	started := "Android sync job started · schedule restore"
	if due > 0 {
		started = "Android sync job started · due " + time.Unix(due, 0).UTC().Format(time.RFC3339)
	}
	journal.Add("", "info", started)
	for _, detail := range diagnostics {
		journal.Add("", "detail", "Job start conditions · "+detail)
	}
	changed := make(chan struct{}, 1)
	c.wakeChanged, c.windows = changed, make(map[string]*syncWindow)
	c.mu.Unlock()

	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
		c.mu.Lock()
		defer c.mu.Unlock()
		c.wakeChanged, c.windows = nil, nil
		if c.journal == nil {
			c.stopDeviceLocked()
			err = errors.Join(err, journal.CloseDisk())
		}
	}()
	skipped := make(map[string]windowSlot)
	dir := filepath.Join(dataDir, "repositories")
	// A cold start, a concurrent alarm and a settings change share this coordinator.
	armed := int64(-2)
	arm := func(next int64) error {
		if next == armed {
			return nil
		}
		if err := schedule(next); err != nil {
			return err
		}
		armed = next
		journal.Add("", "info", syncRequestMessage(next))
		return nil
	}
	for ctx.Err() == nil {
		c.mu.Lock()
		now := time.Now()
		next, scanErr := c.openWindowsLocked(ctx, dir, now, due, journal, skipped, &workers, arm)
		due = 0
		if scanErr != nil {
			c.mu.Unlock()
			journal.Add("", "error", "Read scheduled sync settings: "+scanErr.Error())
			return scanErr
		}
		idle := len(c.windows) == 0
		c.mu.Unlock()
		if idle {
			return nil
		}
		// While one repository is transferring, another can enter its own
		// window. Sleep until that boundary or an actual state change.
		var timer *time.Timer
		var deadline <-chan time.Time
		if next >= 0 {
			timer = time.NewTimer(time.Until(time.Unix(next, 0)))
			deadline = timer.C
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-deadline:
		}
		if timer != nil {
			timer.Stop()
		}
	}
	return ctx.Err()
}

func (c *mobileCatalog) openWindowsLocked(ctx context.Context, dir string, now time.Time, jobDue int64, journal *replica.Journal, skipped map[string]windowSlot, workers *sync.WaitGroup, arm func(int64) error) (int64, error) {
	attached, _, err := replica.ReadRegistrations(dir)
	if err != nil {
		return -1, err
	}
	next := int64(-1)
	for _, cfg := range attached {
		next = earlierDue(next, futureWindow(cfg, now))
	}
	if err := arm(next); err != nil {
		return -1, fmt.Errorf("schedule next sync window: %w", err)
	}
	var startWorkers []func()
	for _, root := range slices.Sorted(maps.Keys(attached)) {
		if c.windows[root] != nil {
			continue
		}
		cfg := attached[root]
		due := nextWindow(cfg, now, skipped[root])
		timing := cfg.SyncTiming()
		start, end := timing.Window(now)
		slot := windowSlot{timing, start}
		if due.IsZero() || due.After(now) {
			if jobDue > 0 && !due.IsZero() && jobDue == start.Unix() && !now.Before(end) && cfg.LastSyncSlot < start.Unix() {
				journal.Add(root, "warning", fmt.Sprintf("Missed scheduled sync · %s–%s UTC · woke at %s UTC", start.Format("15:04"), end.Format("15:04"), now.UTC().Format("15:04:05")))
			}
			continue
		}
		r := c.live[root]
		if r == nil {
			if err = c.ensureDeviceLocked(dir, journal, true); err != nil {
				return -1, err
			}
			r, err = c.device.OpenFolder(root, cfg.Folder, true, nil)
			if err != nil {
				journal.Add(root, "error", "Scheduled sync could not open "+cfg.Name+": "+err.Error())
				skipped[root] = slot
				continue
			}
		}
		work, cancel := context.WithCancel(ctx)
		w := &syncWindow{slot, r, cfg.Peers, cancel}
		c.windows[root] = w
		journal.Add(root, "info", fmt.Sprintf("Scheduled sync · %s · window %s–%s UTC · %d saved peers · %s late",
			cfg.Name, start.Format("15:04"), end.Format("15:04"), len(cfg.Peers), now.Sub(start).Round(time.Second)))
		startWorkers = append(startWorkers, func() {
			err := r.ScheduledWindow(work, end)
			c.mu.Lock()
			defer c.mu.Unlock()
			if work.Err() != nil {
				journal.Add(root, "warning", "Scheduled sync interrupted")
			} else {
				skipped[root] = slot
				if _, saveErr := r.FinishSyncWindow(start, timing); saveErr != nil {
					err = errors.Join(err, saveErr)
				}
				if err != nil {
					journal.AddError(root, fmt.Errorf("scheduled sync: %w", err))
				}
			}
			cancel()
			if c.live[root] != r {
				r.Close()
			}
			delete(c.windows, root)
			c.signalWindowsLocked()
		})
	}
	// All due listeners are ready before the first outgoing probe.
	for _, run := range startWorkers {
		workers.Go(run)
	}
	return next, nil
}
