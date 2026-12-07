package engine

import (
	"context"

	"fmt"
	"strings"

	"github.com/UberDever/muh-disk/native/catalog"
)

func removalKind(kind string) bool {
	return kind == "added" || kind == "restored" || kind == "modified"
}

// ReviewFiles attaches an identity to each local file eligible for deletion.
// Reading a review never hashes an added file simply to enable its remove button.
func (e *Engine) ReviewFiles(ctx context.Context) ([]string, map[string]catalog.LocalRemoval, error) {
	if err := e.lock(ctx); err != nil {
		return nil, nil, err
	}
	defer e.unlock()
	if e.view().Detached {
		return nil, nil, ErrDetached
	}
	lines, err := e.reviewChanges(ctx)
	if err != nil {
		return nil, nil, err
	}
	local := make(map[string]catalog.LocalRemoval)
	for _, line := range lines {
		if err = ctx.Err(); err != nil {
			return nil, nil, err
		}
		kind, p, ok := strings.Cut(line, "\t")
		if !ok || !removalKind(kind) {
			continue
		}
		// A raced or unsupported path stays in review without a delete action.
		token, err := catalog.RemovalCandidate(e.root, p, kind)
		if err != nil {
			continue
		}
		local[p] = token
	}
	return lines, local, nil
}

func (e *Engine) currentRemoval(ctx context.Context, p string) (catalog.LocalRemoval, error) {
	if e.view().Detached {
		return catalog.LocalRemoval{}, ErrDetached
	}
	kind, err := catalog.RemovalKind(ctx, e.root, p, e.view().Rules)
	if err != nil {
		return catalog.LocalRemoval{}, err
	}
	if removalKind(kind) {
		return catalog.RemovalCandidate(e.root, p, kind)
	}
	return catalog.LocalRemoval{}, fmt.Errorf("%q is no longer an added, restored or modified file in this review", p)
}

// ReviewLocalRemoval prepares a CLI confirmation for one current review path.
func (e *Engine) ReviewLocalRemoval(ctx context.Context, p string) (catalog.LocalRemoval, error) {
	if err := e.lock(ctx); err != nil {
		return catalog.LocalRemoval{}, err
	}
	defer e.unlock()
	candidate, err := e.currentRemoval(ctx, p)
	if err != nil {
		return catalog.LocalRemoval{}, err
	}
	return catalog.PrepareLocalRemoval(ctx, e.root, candidate)
}

func (e *Engine) PrepareLocalRemoval(ctx context.Context, r catalog.LocalRemoval) (catalog.LocalRemoval, error) {
	if err := e.lock(ctx); err != nil {
		return catalog.LocalRemoval{}, err
	}
	defer e.unlock()
	if err := e.checkRemoval(ctx, r); err != nil {
		return catalog.LocalRemoval{}, err
	}
	return catalog.PrepareLocalRemoval(ctx, e.root, r)
}

func (e *Engine) checkRemoval(ctx context.Context, r catalog.LocalRemoval) error {
	current, err := e.currentRemoval(ctx, r.Path)
	if err != nil {
		return err
	}
	current.SHA256 = r.SHA256
	if current != r {
		return fmt.Errorf("%q changed; refresh the review before deleting", r.Path)
	}
	return nil
}

// RemoveFromDevice never stages a Git deletion or changes a blob, job or receipt.
func (e *Engine) RemoveFromDevice(ctx context.Context, r catalog.LocalRemoval) error {
	if err := e.lock(ctx); err != nil {
		return err
	}
	defer e.unlock()
	if err := e.checkRemoval(ctx, r); err != nil {
		return err
	}
	return catalog.RemoveReviewedLocal(ctx, e.root, r)
}
