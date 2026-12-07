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
		retained[f.CID] = retained[f.CID] || !f.Released
	}
	for cid, needed := range retained {
		if !needed {
			if err := e.node.DropStage(ctx, cid); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

// expire checks the current incarnation of the file and verifies that outgoing
// bytes can still be read when delivery has yet to complete.
func (e *Engine) expire(ctx context.Context, f catalog.LocalFile, now time.Time) error {
	e.mu.Lock()
	active := e.cancelJobs[f.Path] != nil
	e.mu.Unlock()
	if active {
		return nil
	}
	current, err := catalog.IsOriginal(e.root, f.Blob)
	if err != nil || !current {
		return err
	}
	if !f.Released {
		if err := e.node.VerifyStage(ctx, f.CID); err != nil {
			return fmt.Errorf("keep %s: verify staged copy: %w", f.Path, err)
		}
	}
	return catalog.Expire(ctx, e.root, f.Blob, now)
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
	keep := map[catalog.Blob]bool{}
	for _, r := range receipts {
		if r.Device == e.node.ID() {
			keep[r.Blob] = true
		} else {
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
	tracked, trackErr := gitstore.Tracked(e.root)
	if trackErr != nil {
		return errors.Join(err, trackErr)
	}
	inIndex := make(map[string]bool, len(tracked))
	for _, path := range tracked {
		inIndex[path] = true
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		// A past ACK is a durable retention promise for those exact bytes.
		if keep[f.Blob] || inIndex[f.Path] || f.Pulled || !f.ExpiredAt.IsZero() || now.Before(f.StagedAt) || (ttl > 0 && now.Sub(f.StagedAt) < ttl) {
			if f.Expiring {
				err = errors.Join(err, catalog.RestorePending(ctx, e.root, f.Blob))
			}
			continue
		}
		err = errors.Join(err, e.expire(ctx, f, now))
	}
	return err
}
