package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/gitstore"
)

func parseTTL(input string) (time.Duration, error) {
	value := strings.ToLower(strings.TrimSpace(input))
	switch value {
	case "none", "0d":
		return -1, nil
	case "off", "full", "0":
		return 0, nil
	}
	if days, ok := strings.CutSuffix(value, "d"); ok {
		n, err := strconv.ParseUint(days, 10, 64)
		if err == nil && n > 0 && n <= math.MaxInt64/uint64(24*time.Hour) {
			return time.Duration(n) * 24 * time.Hour, nil
		}
	} else if d, err := time.ParseDuration(value); err == nil && d > 0 {
		return d, nil
	}
	return 0, fmt.Errorf("invalid original TTL %q (use full, a duration such as 7d, or none)", input)
}
func formatTTL(d time.Duration) string {
	if d < 0 {
		return "none (immediately after staging)"
	}
	if d == 0 {
		return "off"
	}
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	}
	return d.String()
}

// migrateStages moves identifiable 0.1.1 outgoing data out of the original shared
// cache before the listener or background workers can admit other data.
func (e *Engine) migrateStages(ctx context.Context) error {
	s := e.view()
	if s.StagesMigrated {
		return nil
	}
	localJobs := make(map[string]bool, len(s.Jobs))
	for _, j := range s.Jobs {
		localJobs[j.Path] = true
	}
	candidates, preserve, err := catalog.LegacyCandidates(e.root, e.node.ID(), localJobs)
	if err != nil {
		return err
	}
	var roots []string
	for _, b := range candidates {
		roots = append(roots, b.CID)
	}
	for _, j := range s.Jobs {
		preserve = append(preserve, j.CID)
	}
	if s.Published.CID != "" {
		preserve = append(preserve, s.Published.CID)
	}
	for _, tip := range s.Incoming {
		if tip.CID != "" {
			preserve = append(preserve, tip.CID)
		}
	}
	if err = e.node.MigrateLegacyStages(ctx, roots, preserve); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, b := range candidates {
		ok, err := e.node.HasStage(b.CID)
		if err != nil {
			return err
		}
		if ok {
			if err = catalog.AdoptStage(e.root, b, now); err != nil {
				return err
			}
		}
	}
	return e.update(func(s *record) { s.StagesMigrated = true })
}

// NextRetentionCheck returns the first time a local staged original may need
// expiry. Receipt-driven stage cleanup runs when metadata arrives.
func (e *Engine) NextRetentionCheck(now time.Time) (time.Time, error) {
	ttl := e.view().Rules.OriginalTTL
	if ttl == 0 {
		return time.Time{}, nil
	}
	files, err := catalog.LocalFiles(e.root)
	var next time.Time
	for _, f := range files {
		if (f.StageRemoved && !f.Released) || f.Pulled || !f.ExpiredAt.IsZero() {
			continue
		}
		due := f.StagedAt.Add(ttl)
		switch {
		case f.Expiring:
			due = now.Add(time.Minute) // follow up after the lease-free verification interval
		case !due.After(now):
			due = now.Add(15 * time.Minute) // retry deferred or ineligible originals opportunistically
		}
		if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	return next, err
}

func (e *Engine) Maintain(ctx context.Context) error {
	if err := e.lock(ctx); err != nil {
		return err
	}
	defer e.unlock()
	if e.view().Detached {
		return ErrDetached
	}
	return e.maintenance(ctx, time.Now().UTC())
}

// releaseStages checkpoints each completed delivery before unlinking its archive.
// Several paths can stage the same CID: the last outstanding path owns the physical bytes.
func (e *Engine) releaseStages(ctx context.Context, files []catalog.LocalFile, acknowledged map[catalog.Blob]bool) error {
	retained := make(map[string]bool, len(files))
	var failures []error
	for i := range files {
		f := &files[i]
		if !f.Released && acknowledged[f.Blob] {
			if err := catalog.MarkReleased(e.root, f.Blob); err != nil {
				failures = append(failures, err)
			} else {
				f.Released = true
			}
		}
		retained[f.CID] = retained[f.CID] || f.Retained()
	}
	var pending map[string]bool
	for cid, needed := range retained {
		if !needed && pending == nil {
			var err error
			pending, err = catalog.PendingStages(e.root)
			if err != nil {
				return errors.Join(errors.Join(failures...), err)
			}
		}
		if !needed && !pending[cid] {
			if err := e.node.DropStage(ctx, cid); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

// Verify outgoing CARs before taking Git's locks. The source is revalidated
// under originMu immediately before reclaiming its bytes.
func (e *Engine) verifyExpiry(ctx context.Context, f catalog.LocalFile) (bool, error) {
	e.mu.Lock()
	active := e.activeJobs[f.Path] != nil
	e.mu.Unlock()
	if active {
		return false, nil
	}
	current, err := catalog.IsOriginal(e.root, f.Blob)
	if err != nil || !current {
		return false, err
	}
	if !f.Released {
		if err := e.node.VerifyStage(ctx, f.CID); err != nil {
			return false, fmt.Errorf("keep %s: verify staged copy: %w", f.Path, err)
		}
	}
	return true, nil
}

func (e *Engine) expiryPermissions(receipts []catalog.Receipt) (func(catalog.Blob) bool, error) {
	// Read each registry once per batch. A staged ordinary file or a historical
	// self-receipt protects the original even when an older pointer is in HEAD.
	accepted, err := catalog.AcceptedBlobs(e.root)
	if err != nil {
		return nil, err
	}
	for _, r := range receipts {
		if r.Device == e.node.ID() {
			delete(accepted, r.Blob)
		}
	}
	tracked, err := gitstore.TrackedPaths(e.root)
	if err != nil {
		return nil, err
	}
	return func(b catalog.Blob) bool { return accepted[b] && !tracked.Overlaps(b.Path) }, nil
}

// maintenance only examines committed receipts. Pairing authorizes registry
// exchange; a receipt may reach this repo through another trusted registry peer.
func (e *Engine) maintenance(ctx context.Context, now time.Time) error {
	files, err := catalog.LocalFiles(e.root)
	if err != nil || len(files) == 0 {
		return err
	}
	receipts, err := catalog.Receipts(e.root)
	if err != nil {
		return err
	}
	remote := map[catalog.Blob]bool{}
	for _, r := range receipts {
		if r.Device != e.node.ID() {
			remote[r.Blob] = true
		}
	}
	err = e.releaseStages(ctx, files, remote)
	ttl := e.view().Rules.OriginalTTL
	if ttl == 0 {
		for _, f := range files {
			if f.Expiring {
				err = errors.Join(err, catalog.RestorePending(ctx, e.root, f.Blob))
			}
		}
		return err
	}
	var candidates []catalog.LocalFile
	var permitted func(catalog.Blob) bool
	for _, f := range files {
		if ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		due := (!f.StageRemoved || f.Released) && !f.Pulled && f.ExpiredAt.IsZero() && !now.Before(f.StagedAt) && (ttl < 0 || now.Sub(f.StagedAt) >= ttl)
		if due && permitted == nil {
			var readErr error
			permitted, readErr = e.expiryPermissions(receipts)
			if readErr != nil {
				return errors.Join(err, readErr)
			}
		}
		if !due || !permitted(f.Blob) {
			if f.Expiring {
				err = errors.Join(err, catalog.RestorePending(ctx, e.root, f.Blob))
			}
			continue
		}
		ok, verifyErr := e.verifyExpiry(ctx, f)
		if verifyErr != nil {
			err = errors.Join(err, verifyErr)
		} else if ok {
			candidates = append(candidates, f)
		}
	}
	if len(candidates) == 0 {
		return err
	}
	return errors.Join(err, e.expireVerified(ctx, candidates, now))
}

func (e *Engine) expireVerified(ctx context.Context, candidates []catalog.LocalFile, now time.Time) error {
	return gitstore.WithIndexLock(e.root, func() error {
		receipts, err := catalog.Receipts(e.root)
		if err != nil {
			return err
		}
		permitted, readErr := e.expiryPermissions(receipts)
		if readErr != nil {
			return readErr
		}
		var failures error
		for _, f := range candidates {
			if ctx.Err() != nil {
				return errors.Join(failures, ctx.Err())
			}
			if permitted(f.Blob) {
				failures = errors.Join(failures, catalog.Expire(ctx, e.root, f.Blob, now))
			} else if f.Expiring {
				failures = errors.Join(failures, catalog.RestorePending(ctx, e.root, f.Blob))
			}
		}
		return failures
	})
}
