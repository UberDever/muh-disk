package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
)

// NextDay is a civil date in the device's timezone. A missed run remains due
// after a restart or timezone change, with no backlog of duplicate daily runs.
type ScheduleStatus struct {
	At, NextDay, LastRun, State, Detail string
	LastSlot                            int64 `json:",omitempty"`
	Finishing                           bool  `json:",omitempty"`
}

// ScheduleStatus reads persisted timing and progress without scanning the worktree.
func (e *Engine) ScheduleStatus() ScheduleStatus {
	e.scheduleMu.Lock()
	defer e.scheduleMu.Unlock()
	r := e.view()
	status := r.Schedule
	status.Detail = r.displayError(status.Detail)
	status.Finishing = status.At != "" && r.hasSameSlotWork()
	if status.State == "Running" && e.scheduleCancel == nil {
		status.State, status.Detail = "Waiting", "Previous run was interrupted."
	}
	return status
}

func (s ScheduleStatus) String() string {
	if s.At == "" {
		return "Automatic update is off."
	}
	lines := []string{fmt.Sprintf("Daily automatic update at %s (device time).", s.At)}
	if s.NextDay != "" {
		lines = append(lines, "Due "+s.NextDay+" "+s.At+".")
	}
	if s.LastRun != "" {
		lines = append(lines, "Last run: "+s.LastRun+".")
	}
	if s.State != "" {
		lines = append(lines, s.State+".")
	}
	if s.Detail != "" {
		lines = append(lines, s.Detail)
	}
	return strings.Join(lines, " ")
}

// SetScheduleWake allows a phone to wake its service when a peer's matching
// scheduled publication arrives. The callback runs after the pack is saved.
func (e *Engine) SetScheduleWake(wake func()) {
	e.scheduleMu.Lock()
	defer e.scheduleMu.Unlock()
	e.scheduleWake = wake
}

func (e *Engine) notifyScheduledArrival(tip content.Tip) {
	e.scheduleMu.Lock()
	s := e.view().Schedule
	wake := e.scheduleWake
	matches := tip.Slot == 0 || s.At == "" || s.LastSlot == tip.Slot || e.scheduleCancel != nil
	e.scheduleMu.Unlock()
	if matches && wake != nil {
		wake()
	}
}

// SetScheduleClock supplies Android's device timezone when configuring a repo.
// Linux uses the system local clock.
func (e *Engine) SetScheduleClock(clock func() time.Time) {
	e.scheduleMu.Lock()
	defer e.scheduleMu.Unlock()
	e.scheduleClock = clock
}

func scheduleDay(now time.Time, at string, includeCurrentMinute bool) string {
	clock := now.Format("15:04")
	if clock > at || (clock == at && !includeCurrentMinute) {
		now = now.AddDate(0, 0, 1)
	}
	return now.Format(time.DateOnly)
}

func (e *Engine) scheduleCommand(action string, args []string) (string, error) {
	if action == "show" && len(args) == 0 {
		return e.ScheduleStatus().String(), nil
	}
	at := ""
	switch {
	case action == "set" && len(args) == 1:
		at = args[0]
		if err := validateScheduleTime(at); err != nil {
			return "", err
		}
	case action == "off" && len(args) == 0:
	default:
		return "", errors.New("use schedule show, schedule set HH:MM, or schedule off")
	}
	next, err := e.saveSettings(&at, nil)
	return next.String(), err
}

func validateScheduleTime(at string) error {
	parsed, err := time.Parse("15:04", at)
	if err != nil || parsed.Format("15:04") != at {
		return errors.New("use a 24-hour local time such as 21:30")
	}
	return nil
}

// Store related settings in one record. Cancel a superseded run only after
// the new schedule is durable. Reapplying the same time preserves its history.
func (e *Engine) saveSettings(at *string, apply func(*record)) (ScheduleStatus, error) {
	e.scheduleMu.Lock()
	defer e.scheduleMu.Unlock()
	next := e.view().Schedule
	changed := at != nil && next.At != *at
	if changed {
		next = ScheduleStatus{LastRun: next.LastRun}
		if *at != "" {
			now := time.Now()
			if e.scheduleClock != nil {
				now = e.scheduleClock()
			}
			next.At, next.NextDay, next.State = *at, scheduleDay(now, *at, true), "Scheduled"
		}
	}
	if changed || apply != nil {
		err := e.update(func(s *record) {
			if changed {
				s.Schedule = next
			}
			if apply != nil {
				apply(s)
			}
		})
		if err != nil {
			return ScheduleStatus{}, err
		}
	}
	if changed {
		if e.scheduleCancel != nil {
			e.scheduleCancel()
		}
		e.retrySchedule = time.Time{}
	}
	return next, nil
}

// Due reports whether the daily slot can run at the supplied device time.
func (s ScheduleStatus) Due(now time.Time) bool {
	today := now.Format(time.DateOnly)
	return s.At != "" && (s.NextDay < today || (s.NextDay == today && now.Format("15:04") >= s.At))
}

const scheduleRetry = time.Minute

// RunScheduled makes at most one attempt per repo at a time. Probing and
// downloading run outside the command lock so status and cancellation stay live.
func (e *Engine) RunScheduled(parent context.Context, now time.Time) error {
	e.scheduleMu.Lock()
	s := e.view()
	finishing := !s.Schedule.Due(now)
	slot := s.Schedule.LastSlot
	if s.Detached || s.Schedule.At == "" || (finishing && !s.hasSameSlotWork()) || e.scheduleCancel != nil || now.Before(e.retrySchedule) {
		e.scheduleMu.Unlock()
		return nil
	}
	if !finishing {
		planned, err := time.ParseInLocation(time.DateOnly+" 15:04", s.Schedule.NextDay+" "+s.Schedule.At, now.Location())
		if err != nil {
			e.scheduleMu.Unlock()
			return err
		}
		slot = planned.Unix()
	}
	started := time.Now()
	ctx, cancel := e.untilClose(parent)
	e.scheduleCancel = cancel
	e.scheduleMu.Unlock()
	defer func() {
		cancel()
		e.scheduleMu.Lock()
		e.scheduleCancel = nil
		e.scheduleMu.Unlock()
	}()

	lan, peers, err := e.scheduledPeers(ctx)
	result := updateResult{}
	state, detail := "Waiting", "Waiting for a paired peer on the local network."
	if err == nil && len(peers) > 0 {
		if err = e.update(func(r *record) {
			if ctx.Err() == nil && r.Schedule.At == s.Schedule.At {
				r.Schedule.State, r.Schedule.Detail = "Running", ""
				r.Schedule.Finishing = finishing
			}
		}); err == nil {
			result, err = e.runAutomatic(lan, peers, slot, finishing)
		}
		if err == nil {
			state, detail = "Completed", result.String()
		}
	}
	if err != nil {
		detail = strings.TrimSpace(result.String() + " " + err.Error())
	}

	e.scheduleMu.Lock()
	defer e.scheduleMu.Unlock()
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), e.update(func(r *record) {
			if r.Schedule.At == s.Schedule.At && r.Schedule.State == "Running" {
				r.Schedule.State, r.Schedule.Detail = "Waiting", "Previous run was interrupted."
			}
		}))
	}
	completed := now.Add(time.Since(started))
	if state != "Completed" {
		e.retrySchedule = completed.Add(scheduleRetry)
	}
	return errors.Join(err, e.update(func(r *record) {
		r.Schedule.State, r.Schedule.Detail = state, detail
		if state == "Completed" {
			r.Schedule.Finishing = false
			if !finishing {
				r.Schedule.LastSlot = slot
				r.Schedule.LastRun = completed.Format(time.RFC3339)
				r.Schedule.NextDay = scheduleDay(completed, r.Schedule.At, false)
			}
		}
	}))
}

// Peers running the same daily slot can publish after our first fetch. Finish
// receiving that slot without committing a second batch of local edits.
func (s record) hasSameSlotWork() bool {
	if s.Schedule.Finishing {
		return true
	}
	if s.Schedule.LastSlot == 0 {
		return false
	}
	for id, tip := range s.Incoming {
		if tip.Slot == s.Schedule.LastSlot && tip.Commit != s.Applied[id] {
			return true
		}
	}
	return false
}

type updateResult struct {
	received int
	review   []string
	metadata string
}

func (r updateResult) String() string {
	if r.metadata == "" && len(r.review) == 0 && r.received == 0 {
		return ""
	}
	msg := strings.TrimSpace(fmt.Sprintf("%s Received %d new blobs.", r.metadata, r.received))
	if len(r.review) > 0 {
		msg += " For manual review: " + strings.Join(r.review, "; ") + "."
	}
	return msg
}

func trustedSubset(available, paired []content.Peer) []content.Peer {
	ids := make(map[string]bool, len(paired))
	for _, p := range paired {
		ids[p.ID] = true
	}
	var peers []content.Peer
	for _, p := range available {
		if ids[p.ID] {
			peers = append(peers, p)
		}
	}
	return peers
}

func (e *Engine) runAutomatic(ctx context.Context, available []content.Peer, slot int64, finishing bool) (result updateResult, err error) {
	if err := e.lock(ctx); err != nil {
		return result, err
	}
	s := e.view()
	peers := trustedSubset(available, s.Peers)
	if s.Detached || len(peers) == 0 {
		e.unlock()
		return result, errors.New("no paired LAN peer available")
	}
	var failures []error
	oldHead, err := gitstore.Head(e.root)
	if err != nil {
		e.unlock()
		return result, err
	}
	sources := peers
	if finishing {
		sources = s.Peers
	} // matching announcements already deposited a complete pack
	for _, peer := range sources {
		if err := e.fetchScheduled(ctx, peer, slot, finishing); err != nil {
			if errors.Is(err, gitstore.ErrNeedsReview) {
				result.review = append(result.review, fmt.Sprintf("%s: %v", peer.Label(), err))
			} else {
				failures = append(failures, fmt.Errorf("%s: %w", peer.Label(), err))
			}
		}
	}
	if err := ctx.Err(); err != nil {
		e.unlock()
		return result, err
	}
	if !finishing {
		if err := e.commitAdditions(ctx); err != nil {
			if errors.Is(err, gitstore.ErrNeedsReview) {
				result.review = append(result.review, err.Error())
			} else {
				failures = append(failures, err)
			}
		}
		if err := e.publishTo(ctx, peers, slot); err != nil {
			failures = append(failures, err)
		}
	}
	newHead, headErr := gitstore.Head(e.root)
	if headErr == nil {
		result.metadata = syncSummary(oldHead, newHead, s, e.view(), nil)
	} else {
		failures = append(failures, headErr)
	}
	plan, planErr := e.planMissingPulls(ctx, &result, true)
	e.unlock()
	if planErr != nil {
		failures = append(failures, planErr)
	}
	for _, b := range plan {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		_, ack, err := e.deliver(ctx, b.Path, b.CID, peers, nil)
		if err != nil {
			if errors.Is(err, catalog.ErrDestinationOccupied) {
				result.review = append(result.review, b.Path)
			} else {
				failures = append(failures, fmt.Errorf("%s: %w", b.Path, err))
			}
			continue
		}
		if ack != nil {
			result.received++
		}
	}
	return result, errors.Join(failures...)
}

func (e *Engine) fetchScheduled(ctx context.Context, peer content.Peer, slot int64, finishing bool) error {
	incoming := e.view().Incoming[peer.ID]
	tip := incoming
	if finishing {
		if tip.Slot != slot || tip.Commit == "" {
			return nil
		}
	} else {
		call, cancel := context.WithTimeout(ctx, 7*time.Second)
		remote, err := e.node.Head(call, peer)
		cancel()
		if err != nil {
			return err
		}
		if remote.Commit != "" {
			tip = remote
		}
	}
	providers := []content.Peer{peer}
	if finishing {
		providers = nil
	}
	err := e.integrate(ctx, peer.ID, tip, providers, true)
	if incoming.Commit == "" || incoming.Commit != tip.Commit || (err != nil && !errors.Is(err, gitstore.ErrNeedsReview)) {
		return err
	}
	save := e.update(func(s *record) {
		if s.Incoming[peer.ID] != incoming {
			return
		}
		if err == nil {
			delete(s.Incoming, peer.ID)
		} else {
			// Preserve the full peer tip for review; do not loop this slot on a dispute.
			incoming.Slot = 0
			s.Incoming[peer.ID] = incoming
		}
	})
	return errors.Join(err, save)
}

// Queue only missing paths. Preserve local custody records (including TTL
// removals), existing files and explicit manual pause/cancel decisions. Jobs
// survive process death and can only restart automatically on an eligible LAN.
func (e *Engine) planMissingPulls(ctx context.Context, result *updateResult, scheduled bool) ([]catalog.Blob, error) {
	blobs, err := catalog.List(e.root)
	if err != nil {
		return nil, err
	}
	origins, err := catalog.LocalFiles(e.root)
	if err != nil {
		return nil, err
	}
	known := make(map[catalog.Blob]bool, len(origins))
	for _, f := range origins {
		known[f.Blob] = true
	}
	jobs := e.view().Jobs
	byPath := make(map[string]int, len(jobs))
	for i, j := range jobs {
		byPath[j.Path] = i
	}
	var plan []catalog.Blob
	var queue []Job
	for _, b := range blobs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if known[b] {
			continue
		}
		i, exists := byPath[b.Path]
		if exists {
			j := jobs[i]
			if j.State == "paused" || j.State == "cancelled" {
				continue
			}
			if j.CID == b.CID {
				if j.Scheduled && j.State != "received" {
					if !scheduled {
						j.Scheduled = false
						queue = append(queue, j)
					}
					plan = append(plan, b)
				}
				continue
			}
			if !j.Scheduled && j.State != "received" {
				continue
			}
		}
		missing, err := freshDestination(e.root, b.Path)
		if err != nil {
			return nil, err
		}
		if !missing {
			result.review = append(result.review, b.Path)
			continue
		}
		plan = append(plan, b)
		queue = append(queue, Job{Path: b.Path, CID: b.CID, Size: b.Size, Scheduled: scheduled, State: "queued"})
	}
	if len(queue) == 0 {
		return plan, nil
	}
	err = e.update(func(s *record) {
		for _, j := range queue {
			if i, exists := byPath[j.Path]; exists {
				s.Jobs[i] = j
			} else {
				s.Jobs = append(s.Jobs, j)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// Never follow a symlink when deciding whether to enqueue a background write.
func freshDestination(root, rel string) (bool, error) {
	current := root
	components := strings.Split(filepath.FromSlash(rel), string(os.PathSeparator))
	for i, part := range components {
		current = filepath.Join(current, part)
		st, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if !st.IsDir() || i == len(components)-1 {
			return false, nil
		}
	}
	return false, nil
}
