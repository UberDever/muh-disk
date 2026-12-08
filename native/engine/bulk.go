package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"strings"

	"github.com/UberDever/muh-disk/native/catalog"
)

// The catalog is ordered by repo-relative path. Iterate it in that order so
// the union is stable regardless of selector order and overlapping globs.
func selectBlobs(blobs []catalog.Blob, selectors []string) ([]catalog.Blob, error) {
	if len(selectors) == 0 {
		return blobs, nil
	}
	byPath := make(map[string]int, len(blobs))
	for i, b := range blobs {
		byPath[b.Path] = i
	}
	matches := make([]bool, len(blobs))
	for _, selector := range selectors {
		p := strings.TrimPrefix(selector, "./")
		if p == "" || p == "." || p != path.Clean(p) || path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsRune(p, 0) {
			return nil, fmt.Errorf("invalid repo-relative selector %q", selector)
		}
		if i, ok := byPath[p]; ok {
			matches[i] = true
			continue
		}
		if !strings.ContainsAny(p, `*?[\`) {
			return nil, fmt.Errorf("no committed blob at %q", selector)
		}
		if _, err := path.Match(p, ""); err != nil {
			return nil, fmt.Errorf("invalid blob pattern %q: %w", selector, err)
		}
		anchored := strings.Contains(selector, "/")
		found := false
		for i, b := range blobs {
			name := b.Path
			if !anchored {
				name = path.Base(name)
			}
			matched, _ := path.Match(p, name)
			if matched {
				found = true
				matches[i] = true
			}
		}
		if !found {
			return nil, fmt.Errorf("no committed blobs match %q", selector)
		}
	}
	var out []catalog.Blob
	for i, matched := range matches {
		if matched {
			out = append(out, blobs[i])
		}
	}
	return out, nil
}

type jobVersion struct{ path, cid string }
type pullBatch struct {
	attempts map[jobVersion]*transferAttempt
}

type pullPlan struct {
	blobs         []catalog.Blob
	exact         bool
	alreadyActive bool
	skipped       int
}

func (e *Engine) queuePull(ctx context.Context, selectors []string, batch *pullBatch) (pullPlan, error) {
	var plan pullPlan
	if err := e.lock(ctx); err != nil {
		return plan, err
	}
	defer e.unlock()
	return e.queuePullLocked(ctx, selectors, false, batch)
}

func (e *Engine) queuePullLocked(ctx context.Context, selectors []string, pendingOnly bool, batch *pullBatch) (pullPlan, error) {
	var plan pullPlan
	if e.view().Detached {
		return plan, ErrDetached
	}
	catalogBlobs, err := catalog.List(e.root)
	if err != nil {
		return plan, err
	}
	plan.blobs, err = selectBlobs(catalogBlobs, selectors)
	if err != nil || len(plan.blobs) == 0 {
		return plan, err
	}
	plan.exact = len(selectors) == 1 && len(plan.blobs) == 1 && strings.TrimPrefix(selectors[0], "./") == plan.blobs[0].Path
	if pendingOnly || !plan.exact {
		matched := len(plan.blobs)
		plan.blobs, err = pendingBlobs(ctx, e.root, plan.blobs)
		if err != nil {
			return plan, err
		}
		plan.skipped = matched - len(plan.blobs)
		if len(plan.blobs) == 0 {
			return plan, nil
		}
	}
	if err = ctx.Err(); err != nil {
		return plan, err
	}
	// The engine command lock prevents new writers from registering while the
	// queue is replaced. Copy cancellation handles without holding mu on I/O.
	e.mu.Lock()
	active := maps.Clone(e.activeJobs)
	e.mu.Unlock()
	if batch != nil {
		batch.attempts = make(map[jobVersion]*transferAttempt, len(plan.blobs))
	}
	var superseded []context.CancelFunc
	err = e.update(func(s *record) {
		byPath := make(map[string]int, len(s.Jobs))
		for i, j := range s.Jobs {
			byPath[j.Path] = i
		}
		for _, b := range plan.blobs {
			i, exists := byPath[b.Path]
			key := jobVersion{b.Path, b.CID}
			if batch != nil {
				batch.attempts[key] = nil
			}
			if attempt := active[b.Path]; exists && attempt != nil {
				if s.Jobs[i].CID == b.CID && s.Jobs[i].State == "transferring" {
					if batch != nil {
						batch.attempts[key] = attempt
					}
					if plan.exact {
						plan.alreadyActive = true
					}
					continue
				}
				superseded = append(superseded, attempt.cancel)
			}
			j := Job{Path: b.Path, CID: b.CID, Size: b.Size, State: "queued"}
			if exists {
				s.Jobs[i] = j
			} else {
				s.Jobs = append(s.Jobs, j)
			}
		}
	})
	if err != nil {
		return plan, err
	}
	if batch != nil {
		// Still under the command lock: a daemon cannot finish a newly queued
		// item between its durable admission and the caller observing its writer.
		e.mu.Lock()
		e.pulls[batch] = struct{}{}
		e.mu.Unlock()
	}
	for _, cancel := range superseded {
		cancel()
	}
	return plan, nil
}

func blobCount(n int) string {
	if n == 1 {
		return "1 blob"
	}
	return fmt.Sprintf("%d blobs", n)
}

// QueuePull persists the complete manual selection. An Android or daemon worker
// can call Tick after returning control to the user.
func (e *Engine) QueuePull(ctx context.Context, selectors ...string) (string, error) {
	plan, err := e.queuePull(ctx, selectors, nil)
	if err != nil {
		return "", err
	}
	return plan.queuedMessage(), nil
}

func (plan pullPlan) queuedMessage() string {
	if len(plan.blobs) == 0 && plan.skipped == 0 {
		return "No committed blobs to pull."
	}
	if plan.exact && len(plan.blobs) > 0 {
		if plan.alreadyActive {
			return "Transfer already in progress for " + plan.blobs[0].Path + "."
		}
		return "Queued transfer for " + plan.blobs[0].Path + "."
	}
	return fmt.Sprintf("Queued %s. Skipped %d existing.", blobCount(len(plan.blobs)), plan.skipped)
}

func (e *Engine) pull(ctx context.Context, selectors []string) (string, error) {
	var batch pullBatch
	plan, err := e.queuePull(ctx, selectors, &batch)
	if err != nil {
		return "", err
	}
	if batch.attempts != nil {
		defer func() { e.mu.Lock(); delete(e.pulls, &batch); e.mu.Unlock() }()
		if trace := TraceSink(ctx); trace != nil {
			trace(plan.queuedMessage())
		}
	}
	if len(plan.blobs) == 0 && plan.skipped == 0 {
		return "No committed blobs to pull.", nil
	}
	if plan.exact {
		if plan.alreadyActive {
			return "", errors.New("transfer already in progress")
		}
		b := plan.blobs[0]
		return e.transferResult(ctx, b.Path, b.CID, &batch)
	}
	created, finished, skipped := 0, 0, plan.skipped
	var firstErr error
	for _, b := range plan.blobs {
		if err := ctx.Err(); err != nil {
			if !errors.Is(firstErr, err) {
				firstErr = errors.Join(firstErr, err)
			}
			break
		}
		wrote, ack, err := e.deliver(ctx, b.Path, b.CID, nil, &batch)
		if wrote {
			created++
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", b.Path, err)
			}
			continue
		}
		if ack != nil {
			finished++
			if !wrote {
				skipped++
			}
		}
	}
	summary := fmt.Sprintf("Created %d locally. Skipped %d existing.", created, skipped)
	if remaining := len(plan.blobs) - finished; remaining > 0 {
		summary += fmt.Sprintf(" %d unfinished. See repo job list --tag unfinished.", remaining)
	}
	return summary, firstErr
}
