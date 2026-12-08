package engine

import (
	"context"
	"errors"
	"fmt"
	"github.com/UberDever/muh-disk/native/catalog"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
)

const metadataAttemptLimit = 3
const metadataRetryDelay = 15 * time.Second

var ErrSyncCancelled = errors.New("metadata sync cancelled after 3 failed attempts")

// Only peer I/O consumes the retry budget. Local Git, disk and conflict
// errors retain their own recovery paths.
type peerIOError struct{ error }

func (e peerIOError) Unwrap() error { return e.error }

func (s *record) resetMetadataRetry() {
	s.MetadataFailures = 0
	s.MetadataRetryAt = time.Time{}
	s.LastError = ""
}

func (e *Engine) integrate(ctx context.Context, id string, t content.Tip, providers []content.Peer, automatic bool) error {
	if t.Commit == "" || e.view().Applied[id] == t.Commit {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(e.statePath), "pack-*")
	if err != nil {
		return err
	}
	defer func() { f.Close(); os.Remove(f.Name()) }()
	if err = e.node.Write(ctx, t.CID, f, providers); err != nil {
		if len(providers) > 0 {
			return peerIOError{err}
		}
		return err
	}
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}
	if automatic {
		err = e.integrateScheduled(ctx, id, t.Commit, f)
	} else {
		err = gitstore.Integrate(e.root, id, t.Commit, f)
	}
	if err != nil {
		if !automatic && errors.Is(err, gitstore.ErrConflict) {
			if save := e.update(func(s *record) {
				s.Conflict = id
				s.Commit = s.BackgroundCommit
				s.Push = false
				s.LastError = err.Error()
			}); save != nil {
				return errors.Join(err, save)
			}
		}
		return err
	}
	return e.update(func(s *record) {
		if s.Applied == nil {
			s.Applied = map[string]string{}
		}
		s.Applied[id] = t.Commit
		delete(s.ReviewIncoming, id)
	})
}
func (e *Engine) fetch(ctx context.Context) error {
	var failures []error
	for _, p := range e.view().Peers {
		// A push deposits the pack at this receiver. It can be integrated after its sender goes offline.
		s := e.view()
		incoming := s.Incoming[p.ID]
		hadNew := incoming.Commit != "" && s.Applied[p.ID] != incoming.Commit
		if hadNew {
			if err := e.integrate(ctx, p.ID, incoming, nil, false); err != nil {
				return err
			}
		}
		if incoming.Commit != "" {
			if err := e.update(func(s *record) {
				if s.Incoming[p.ID] == incoming {
					delete(s.Incoming, p.ID)
				}
			}); err != nil {
				return err
			}
		}
		call, done := context.WithTimeout(ctx, 7*time.Second)
		tip, err := e.node.Head(call, p)
		done()
		p.Name = e.view().peerByID(p.ID).Name
		if log := TraceSink(ctx); log != nil {
			log("Fetching from " + p.Label())
		}
		if err != nil {
			if !hadNew {
				failures = append(failures, peerIOError{fmt.Errorf("fetch from %s: %w", p.Label(), err)})
			}
			continue
		}
		if err = e.integrate(ctx, p.ID, tip, []content.Peer{p}, false); err != nil {
			return fmt.Errorf("integrate metadata from %s: %w", p.Label(), err)
		}
	}
	return errors.Join(failures...)
}
func (e *Engine) publish(ctx context.Context) error {
	return e.publishTo(ctx, e.view().Peers, 0)
}

func (e *Engine) publishTo(ctx context.Context, peers []content.Peer, slot int64) error {
	head, err := gitstore.Head(e.root)
	if err != nil {
		return err
	}
	if head == "" {
		return nil
	}
	tip := e.view().Published
	if tip.Commit != head {
		r, w := io.Pipe()
		go func() { w.CloseWithError(gitstore.Export(e.root, w)) }()
		cid, err := e.node.Add(ctx, r)
		r.CloseWithError(err)
		if err != nil {
			return err
		}
		tip = content.Tip{Commit: head, CID: cid}
		if err = e.update(func(s *record) { s.Published = tip }); err != nil {
			return err
		}
	}
	tip.Slot = slot
	var failures []error
	for _, p := range peers {
		if e.view().Sent[p.ID] == head {
			continue
		}
		call, done := context.WithTimeout(ctx, 90*time.Second)
		err = e.node.Announce(call, p, tip)
		done()
		p.Name = e.view().peerByID(p.ID).Name
		if log := TraceSink(ctx); log != nil {
			log("Publishing " + head + " to " + p.Label())
		}
		if err != nil {
			failures = append(failures, peerIOError{fmt.Errorf("publish to %s: %w", p.Label(), err)})
			continue
		}
		if err = e.update(func(s *record) {
			if s.Sent == nil {
				s.Sent = map[string]string{}
			}
			s.Sent[p.ID] = head
		}); err != nil {
			return err
		}
	}
	return errors.Join(failures...)
}

// metadata is called with the repository command lock held. Each completed step is
// checkpointed; duplicate retries of imports, commits and announcements are harmless.
func (e *Engine) metadata(ctx context.Context, phase func(string)) error {
	s := e.view()
	if s.Conflict != "" {
		return fmt.Errorf("resolve conflict with %s", s.peerByID(s.Conflict).Label())
	}
	if s.Fetch {
		if phase != nil {
			phase("Fetching peer metadata")
		}
		if err := e.fetch(ctx); err != nil {
			return err
		}
		if err := e.update(func(s *record) { s.Fetch = false; s.LastError = "" }); err != nil {
			return err
		}
	}
	if e.view().Commit {
		if err := e.commitLocal(phase); err != nil {
			return err
		}
	}
	if e.view().Push {
		if phase != nil {
			phase("Publishing metadata")
		}
		if err := e.publish(ctx); err != nil {
			return err
		}
		if err := e.update(func(s *record) { s.Push = false; s.LastError = "" }); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) commitLocal(phase func(string)) error {
	if phase != nil {
		phase("Creating local Git commit")
	}
	if err := catalog.CommitReviewed(e.root, "Update files and blob metadata"); err != nil {
		return err
	}
	return e.update(func(s *record) { s.Commit = false; s.BackgroundCommit = false })
}

func (e *Engine) runMetadata(ctx context.Context, phase func(string)) error {
	err := e.metadata(ctx, phase)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		if n := e.view().MetadataFailures; n > 0 && n < metadataAttemptLimit {
			return e.update((*record).resetMetadataRetry)
		}
		return nil
	}
	var peerErr peerIOError
	if !errors.As(err, &peerErr) {
		return errors.Join(err, e.update(func(s *record) { s.LastError = err.Error() }))
	}
	// Checkpoint the deadline or cancellation before releasing the repo lock.
	// Both Android workers and the Linux daemon consult the same record.
	if save := e.update(func(s *record) {
		s.MetadataFailures++
		if s.MetadataFailures < metadataAttemptLimit {
			delay := metadataRetryDelay << (s.MetadataFailures - 1)
			s.MetadataRetryAt = time.Now().Add(delay)
			err = fmt.Errorf("metadata attempt %d/%d failed, retry in %s: %w", s.MetadataFailures, metadataAttemptLimit, delay, err)
		} else {
			s.Fetch, s.Push = false, false
			s.MetadataRetryAt = time.Time{}
			if len(s.Requests) > 0 && s.Requests[0].Action == "receive missing" {
				s.Requests = s.Requests[1:]
			}
			err = fmt.Errorf("%w. Run repo sync to try again: %w", ErrSyncCancelled, err)
		}
		s.LastError = err.Error()
	}); save != nil {
		return errors.Join(err, save)
	}
	// A failed fetch may have prevented the local commit from running.
	// Finish the reviewed index offline. The Commit flag survives a restart.
	if errors.Is(err, ErrSyncCancelled) && e.view().Commit {
		return errors.Join(err, e.commitLocal(phase))
	}
	return err
}

// ReceivePublished handles deposited packs independently of an ongoing blob transfer.
func (e *Engine) ReceivePublished(ctx context.Context) (int, error) {
	if err := e.lock(ctx); err != nil {
		return 0, err
	}
	defer e.unlock()
	s := e.view()
	if s.Detached {
		return 0, ErrDetached
	}
	if s.Conflict != "" || len(s.Incoming) == 0 {
		return 0, nil
	}
	return e.receivePublished(ctx, s)
}

// A push already deposited its pack here. Integrate it without contacting the
// sender or capturing unrelated local edits. Leave disputed tips for repo fetch.
func (e *Engine) receivePublished(ctx context.Context, s record) (int, error) {
	var integrated []string
	var failures []error
	for _, peer := range s.Peers {
		tip := s.Incoming[peer.ID]
		sameSchedule := tip.Slot != 0 && s.Schedule.At != "" && tip.Slot == s.Schedule.LastSlot
		if sameSchedule && tip.Commit != s.Applied[peer.ID] {
			continue // The scheduled pass also handles blob downloads for this slot.
		}
		if tip.Commit == "" || s.ReviewIncoming[peer.ID] == tip.Commit {
			continue
		}
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		if log := TraceSink(ctx); log != nil {
			log("Integrating incoming " + tip.Commit + " from " + peer.Label())
		}
		err := e.integrate(ctx, peer.ID, tip, nil, true)
		if err != nil && !errors.Is(err, gitstore.ErrNeedsReview) {
			failures = append(failures, fmt.Errorf("receive metadata from %s: %w", peer.Label(), err))
			continue
		}
		if err == nil && tip.Commit != s.Applied[peer.ID] {
			integrated = append(integrated, peer.Label())
		}
		save := e.update(func(next *record) {
			if next.Incoming[peer.ID] != tip {
				return
			}
			if err != nil {
				if next.ReviewIncoming == nil {
					next.ReviewIncoming = map[string]string{}
				}
				next.ReviewIncoming[peer.ID] = tip.Commit
			} else {
				delete(next.Incoming, peer.ID)
				delete(next.ReviewIncoming, peer.ID)
			}
		})
		failures = append(failures, err, save)
	}
	if report, _ := ctx.Value(workReportKey{}).(func(string, error)); report != nil && len(integrated) > 0 {
		report("Integrated incoming metadata from "+strings.Join(integrated, ", "), nil)
	}
	return len(integrated), errors.Join(failures...)
}

func (e *Engine) Tick(ctx context.Context) error {
	ctx, finish := e.untilClose(ctx)
	defer finish()
	if err := e.lock(ctx); err != nil {
		return err
	}
	if e.view().Detached {
		e.unlock()
		return ErrDetached
	}
	metaErr := e.runQueuedWork(ctx)
	if s := e.view(); metaErr == nil && s.Conflict == "" && len(s.Incoming) > 0 {
		_, metaErr = e.receivePublished(ctx, s)
	}
	maintenanceErr := e.maintenance(ctx, time.Now().UTC())
	e.unlock()
	var errs []error
	for _, j := range e.view().Jobs {
		if !j.Scheduled && (j.State == "queued" || j.State == "waiting" || j.State == "transferring") {
			if ctx.Err() != nil {
				break
			}
			if _, _, err := e.deliver(ctx, j.Path, "", nil, nil); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(append(errs, metaErr, maintenanceErr)...)
}
