package engine

import (
	"context"
	"errors"
	"fmt"
	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
	"slices"
)

func jobIndex(jobs []Job, path string) int {
	return slices.IndexFunc(jobs, func(j Job) bool { return j.Path == path })
}

type transferProgress struct {
	cid, phase string
	bytes      int64
}

// TransferJobs reads the current queue and byte counts without scanning the
// repository or touching the on-disk state. Only the active attempt owns progress.
func (e *Engine) TransferJobs() []Job {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.appendTransfers(nil)
}

// RepositoryJobs takes one snapshot of metadata work and file transfers.
func (e *Engine) RepositoryJobs() []Job {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.appendTransfers(e.state.metadataJobs())
}

func (e *Engine) appendTransfers(jobs []Job) []Job {
	jobs = slices.Grow(jobs, len(e.state.Jobs))
	for _, j := range e.state.Jobs {
		j.Error = e.state.displayError(j.Error)
		if p, ok := e.progress[j.Path]; ok && j.State == "transferring" && j.CID == p.cid {
			j.TransferPhase, j.ReceivedBytes = p.phase, p.bytes
		}
		jobs = append(jobs, j)
	}
	return jobs
}

// QueueJob updates a persisted transfer without waiting for any network I/O.
// Tick handles resumed and retried jobs after this operation returns.
func (e *Engine) QueueJob(ctx context.Context, action, path string) (string, error) {
	switch action {
	case "resume", "retry", "pause", "cancel":
	default:
		return "", fmt.Errorf("unknown job action %q", action)
	}
	err := e.jobAction(ctx, action, path)
	return "Transfer " + path, err
}

func (e *Engine) jobAction(ctx context.Context, action, path string) error {
	if err := e.lock(ctx); err != nil {
		return err
	}
	defer e.unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s := e.view()
	if s.Detached {
		return ErrDetached
	}
	if jobIndex(s.Jobs, path) < 0 {
		return fmt.Errorf("no transfer for %q", path)
	}
	state := "queued"
	switch action {
	case "pause":
		state = "paused"
	case "cancel":
		state = "cancelled"
	}
	if err := e.update(func(s *record) {
		k := jobIndex(s.Jobs, path)
		s.Jobs[k].State = state
		s.Jobs[k].Error = ""
		if state == "queued" {
			s.Jobs[k].Scheduled = false
		}
	}); err != nil {
		return err
	}
	e.mu.Lock()
	if attempt := e.activeJobs[path]; attempt != nil {
		attempt.cancel()
	}
	e.mu.Unlock()
	return nil
}

type transferAttempt struct {
	cancel context.CancelFunc
	done   chan struct{}
	// Published by closing done, including when a file was created before an ACK error.
	created bool
	ack     *bool
	err     error
}

// Admission is serialized with queue selection. A synchronous caller observes
// the actual writer's result, even if a daemon pass finished this item first.
func (e *Engine) deliver(ctx context.Context, path, expectedCID string, lan []content.Peer, batch *pullBatch) (created bool, acknowledged *bool, resultErr error) {
	for {
		if err := e.lock(ctx); err != nil {
			return false, nil, err
		}
		if batch == nil {
			break
		}
		e.mu.Lock()
		observed := batch.attempts[jobVersion{path, expectedCID}]
		owner := e.activeJobs[path]
		e.mu.Unlock()
		if observed == nil && owner == nil {
			break
		}
		e.unlock()
		if observed != nil {
			select {
			case <-observed.done:
				return observed.created, observed.ack, observed.err
			case <-ctx.Done():
				return false, nil, ctx.Err()
			}
		}
		// An older or explicitly superseded attempt still owns this path.
		select {
		case <-owner.done:
		case <-ctx.Done():
			return false, nil, ctx.Err()
		}
	}
	s := e.view()
	i := jobIndex(s.Jobs, path)
	if i < 0 || s.Detached {
		e.unlock()
		return false, nil, nil
	}
	j := s.Jobs[i]
	if j.Scheduled != (lan != nil) || (expectedCID != "" && j.CID != expectedCID) {
		e.unlock()
		return false, nil, nil
	}
	if j.State == "received" && (j.ACKKnown || j.Acknowledged) {
		e.unlock()
		return false, &j.Acknowledged, nil
	}
	if j.State != "queued" && j.State != "transferring" && j.State != "waiting" {
		e.unlock()
		return false, nil, nil
	}
	e.mu.Lock()
	if e.activeJobs[path] != nil {
		e.mu.Unlock()
		e.unlock()
		return false, nil, nil
	}
	ctx, cancel := e.untilClose(ctx)
	attempt := &transferAttempt{cancel: cancel, done: make(chan struct{})}
	e.activeJobs[path] = attempt
	key := jobVersion{path, j.CID}
	for pull := range e.pulls {
		if previous, selected := pull.attempts[key]; selected && previous == nil {
			pull.attempts[key] = attempt
		}
	}
	e.transfers.Add(1)
	defer e.transfers.Done()
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		attempt.created, attempt.ack, attempt.err = created, acknowledged, resultErr
		close(attempt.done)
		delete(e.activeJobs, path)
		delete(e.progress, path)
		e.mu.Unlock()
	}()
	err := e.update(func(s *record) { s.Jobs[i].State = "transferring"; s.Jobs[i].Error = "" })
	e.unlock()
	if err != nil {
		return false, nil, err
	}
	write := TraceSink(ctx)
	if write != nil {
		write(fmt.Sprintf("Receiving %s · %s · %d bytes", j.Path, j.CID, j.Size))
		ctx = content.WithSourceReporter(ctx, func(p content.Peer) { write("Receiving " + j.Path + " from " + e.view().peerByID(p.ID).Label()) })
	}
	b := catalog.Blob{Path: j.Path, CID: j.CID, Size: j.Size}
	lastPhase := ""
	report := func(phase string, bytes int64) {
		if write != nil && lastPhase != phase {
			write(fmt.Sprintf("%s · %s · %d/%d bytes", path, phase, bytes, j.Size))
			lastPhase = phase
		}
		e.mu.Lock()
		e.progress[path] = transferProgress{cid: b.CID, phase: phase, bytes: bytes}
		e.mu.Unlock()
	}
	providers := s.Peers
	if lan != nil {
		providers = trustedSubset(lan, s.Peers)
		if len(providers) == 0 {
			err = errors.New("scheduled peers are no longer paired")
		}
	}
	if err == nil {
		created, err = catalog.InstallCounted(ctx, e.root, b, e.node, providers, report)
	}
	if err == nil {
		report("finalizing", b.Size)
	}
	if lockErr := e.lock(context.Background()); lockErr != nil {
		return created, nil, errors.Join(err, lockErr)
	}
	defer e.unlock()
	current := e.view()
	k := jobIndex(current.Jobs, path)
	if k < 0 || current.Jobs[k].CID != j.CID || current.Jobs[k].State != "transferring" || current.Detached {
		return created, nil, nil
	}
	ack := false
	if err == nil {
		// Rules can change during the network transfer. Make a retention promise
		// with the current policy under the same lock used by repo rules.
		ack, err = catalog.FinalizePull(ctx, e.root, b, e.node, e.node.ID(), current.Rules.OriginalTTL)
	}
	if err == nil && ack {
		var receipt string
		receipt, err = catalog.ACK(e.root, e.node.ID(), b)
		if err == nil {
			err = gitstore.CommitOnly(e.root, "Receive "+b.Path, []string{receipt})
		}
	}
	state, msg := "received", ""
	if err != nil {
		state = "waiting"
		msg = err.Error()
	}
	persist := e.update(func(s *record) {
		s.Jobs[k].State = state
		s.Jobs[k].Error = msg
		s.Jobs[k].ACKKnown = err == nil
		s.Jobs[k].Acknowledged = ack && err == nil
	})
	if write != nil {
		switch {
		case err != nil:
			write(path + " · " + err.Error())
		case persist != nil:
			write(path + " · " + persist.Error())
		case ack:
			write(path + " · received, ACK recorded")
		default:
			write(path + " · received without ACK")
		}
	}
	if err = errors.Join(err, persist); err != nil {
		return created, nil, err
	}
	return created, &ack, nil
}
