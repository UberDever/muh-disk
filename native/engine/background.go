package engine

import (
	"context"
	"errors"
	"fmt"

	"slices"
	"time"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/gitstore"
)

// WorkRequest stores a button's intent before network I/O or scanning starts.
// Selections are resolved against the catalog when the request reaches the front.
type WorkRequest struct {
	Action                       string
	Deletes, Restores, Selectors []string `json:",omitempty"`
}

func (r WorkRequest) clone() WorkRequest {
	r.Selectors = slices.Clone(r.Selectors)
	r.Deletes = slices.Clone(r.Deletes)
	r.Restores = slices.Clone(r.Restores)
	return r
}

func (e *Engine) QueueWork(req WorkRequest) error {
	switch req.Action {
	case "fetch", "push", "sync", "commit", "commit and receive", "pull", "pull pending":
	default:
		return fmt.Errorf("unknown background action %q", req.Action)
	}
	return e.update(func(s *record) {
		if (req.Action == "sync" || req.Action == "fetch") && s.Conflict != "" {
			s.RetryConflict = s.Conflict
		}
		s.Requests = append(s.Requests, req.clone())
	})
}

type workReportKey struct{}

func WithWorkReport(ctx context.Context, report func(string, error)) context.Context {
	return context.WithValue(ctx, workReportKey{}, report)
}

func (e *Engine) runQueuedWork(ctx context.Context) error {
	trace := TraceSink(ctx)
	report, _ := ctx.Value(workReportKey{}).(func(string, error))
	for ctx.Err() == nil {
		s := e.view()
		if s.Conflict != "" {
			if s.RetryConflict != s.Conflict {
				return nil
			}
			err := gitstore.Resolve(e.root, s.Conflict, "retry")
			if save := e.update(func(r *record) {
				r.RetryConflict = ""
				if err == nil {
					r.Conflict = ""
					r.LastError = ""
				} else {
					r.LastError = err.Error()
				}
			}); save != nil {
				return errors.Join(err, save)
			}
			if err != nil {
				return err
			}
			continue
		}
		if s.Fetch || s.Commit || s.Push {
			if time.Now().Before(s.MetadataRetryAt) {
				return nil
			}
			var before string
			var started time.Time
			if report != nil {
				head, err := gitstore.Head(e.root)
				if err != nil {
					return err
				}
				before, started = head, time.Now()
			}
			err := e.runMetadata(ctx, trace)
			if report != nil {
				after, readErr := gitstore.Head(e.root)
				if readErr == nil {
					report(fmt.Sprintf("%s · %s", time.Since(started).Round(time.Millisecond), syncSummary(before, after, s, e.view(), err)), err)
				}
			}
			if err != nil {
				return err
			}
			continue
		}
		if len(s.Requests) == 0 {
			return nil
		}
		req := s.Requests[0]
		if trace != nil {
			trace("Starting " + req.Action)
		}
		started := time.Now()
		msg, err := e.prepareRequest(ctx, req, trace)
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		// Only this repository's serialized worker consumes the head. Concurrent
		// taps can append while staging, and keep their original order.
		if save := e.update(func(r *record) {
			r.Requests = slices.Delete(r.Requests, 0, 1)
			if err != nil {
				r.LastError = err.Error()
				return
			}
			switch req.Action {
			case "fetch", "push", "sync":
				r.resetMetadataRetry()
				r.Fetch = req.Action != "push"
				r.Push = req.Action != "fetch"
			case "commit", "commit and receive":
				r.resetMetadataRetry()
				r.Rules.Reclassify = false
				r.Fetch, r.Commit, r.Push = true, true, true
				r.BackgroundCommit = true
				if req.Action == "commit and receive" {
					r.Requests = append([]WorkRequest{{Action: "receive missing"}}, r.Requests...)
				}
			}
		}); save != nil {
			return errors.Join(err, save)
		}
		if report != nil && (msg != "" || err != nil) {
			report(fmt.Sprintf("%s · %s", time.Since(started).Round(time.Millisecond), msg), err)
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (e *Engine) prepareRequest(ctx context.Context, req WorkRequest, trace func(string)) (string, error) {
	switch req.Action {
	case "fetch", "sync", "push":
		return "", nil
	case "commit", "commit and receive":
		var progress func(int, int, string)
		if trace != nil {
			progress = func(i, total int, path string) { trace(fmt.Sprintf("Inspecting %d/%d · %s", i, total, path)) }
		}
		err := catalog.StageReviewed(catalog.WithScanCache(ctx, &e.scanCache), e.root, e.node, req.Deletes, req.Restores, e.view().Rules, progress, trace)
		if err != nil {
			return "Staging failed", err
		}
		return "Staged reviewed changes", nil
	case "pull", "pull pending":
		plan, err := e.queuePullLocked(ctx, req.Selectors, req.Action == "pull pending", nil)
		if err != nil {
			return "Could not queue transfers", err
		}
		return plan.queuedMessage(), nil
	case "receive missing":
		var result updateResult
		plan, err := e.planMissingPulls(ctx, &result, false)
		if err != nil {
			return "Could not queue missing files", err
		}
		msg := "Queued " + blobCount(len(plan)) + " for transfer"
		if len(result.review) > 0 {
			msg += fmt.Sprintf(" · %d occupied paths left for review", len(result.review))
		}
		return msg, nil
	}
	return "", fmt.Errorf("unknown queued action %q", req.Action)
}

// HasBackgroundWork is used by the Android service between passes. It reads
// only the saved queue, even for repos with thousands of files or receipts.
func (e *Engine) HasBackgroundWork() bool {
	s := e.view()
	if s.Detached {
		return false
	}
	if s.Conflict == "" {
		if len(s.Requests) > 0 || s.Fetch || s.Commit || s.Push {
			return true
		}
		for _, peer := range s.Peers {
			tip := s.Incoming[peer.ID]
			if tip.Commit != "" && tip.Commit != s.Applied[peer.ID] && tip.Commit != s.ReviewIncoming[peer.ID] {
				return true
			}
		}
	} else if s.RetryConflict == s.Conflict {
		return true
	}
	return slices.ContainsFunc(s.Jobs, func(j Job) bool {
		return !j.Scheduled && (j.State == "queued" || j.State == "waiting" || j.State == "transferring")
	})
}
