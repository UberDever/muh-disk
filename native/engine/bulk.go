package engine

import (
	"context"
	"errors"
	"fmt"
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

type pullPlan struct {
	blobs         []catalog.Blob
	exact         bool
	alreadyActive bool
}

func (e *Engine) queuePull(ctx context.Context, selectors []string) (pullPlan, error) {
	var plan pullPlan
	if err := e.lock(ctx); err != nil {
		return plan, err
	}
	defer e.unlock()
	return e.queuePullLocked(ctx, selectors)
}

func (e *Engine) queuePullLocked(ctx context.Context, selectors []string) (pullPlan, error) {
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
	if err = ctx.Err(); err != nil {
		return plan, err
	}
	// The engine command lock prevents new writers from registering while the
	// queue is replaced. Copy cancellation handles without holding mu on I/O.
	e.mu.Lock()
	active := make(map[string]context.CancelFunc, len(e.cancelJobs))
	for p, cancel := range e.cancelJobs {
		active[p] = cancel
	}
	e.mu.Unlock()
	var superseded []context.CancelFunc
	err = e.update(func(s *record) {
		byPath := make(map[string]int, len(s.Jobs))
		for i, j := range s.Jobs {
			byPath[j.Path] = i
		}
		for _, b := range plan.blobs {
			i, exists := byPath[b.Path]
			if cancel := active[b.Path]; exists && cancel != nil {
				if s.Jobs[i].CID == b.CID && s.Jobs[i].State == "transferring" {
					if plan.exact {
						plan.alreadyActive = true
					}
					continue
				}
				superseded = append(superseded, cancel)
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
	plan, err := e.queuePull(ctx, selectors)
	if err != nil {
		return "", err
	}
	if len(plan.blobs) == 0 {
		return "No committed blobs to pull.", nil
	}
	if plan.exact {
		if plan.alreadyActive {
			return "Transfer already in progress for " + plan.blobs[0].Path + ".", nil
		}
		return "Queued transfer for " + plan.blobs[0].Path + ".", nil
	}
	return "Selected " + blobCount(len(plan.blobs)) + " for the transfer queue.", nil
}

func (e *Engine) pull(ctx context.Context, selectors []string) (string, error) {
	plan, err := e.queuePull(ctx, selectors)
	if err != nil {
		return "", err
	}
	if len(plan.blobs) == 0 {
		return "No committed blobs to pull.", nil
	}
	if plan.exact {
		if plan.alreadyActive {
			return "", errors.New("transfer already in progress")
		}
		b := plan.blobs[0]
		return e.transferResult(ctx, b.Path, b.CID)
	}
	received, acks := 0, 0
	var firstErr error
	for _, b := range plan.blobs {
		if err := ctx.Err(); err != nil {
			if !errors.Is(firstErr, err) {
				firstErr = errors.Join(firstErr, err)
			}
			break
		}
		ack, err := e.deliverVersion(ctx, b.Path, b.CID)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", b.Path, err)
			}
			continue
		}
		if ack != nil {
			received++
			if *ack {
				acks++
			}
		}
	}
	summary := fmt.Sprintf("Received %d of %s.", received, blobCount(len(plan.blobs)))
	switch acks {
	case 0:
		summary += " No delivery ACKs recorded."
	case 1:
		summary += " Recorded 1 delivery ACK."
	default:
		summary += fmt.Sprintf(" Recorded %d delivery ACKs.", acks)
	}
	if received != len(plan.blobs) {
		summary += fmt.Sprintf(" %d remaining. Use repo job list --tag unfinished to see which paths remain.", len(plan.blobs)-received)
	}
	return summary, firstErr
}
