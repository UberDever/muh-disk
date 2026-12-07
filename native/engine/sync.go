package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
)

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
		return err
	}
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}
	if automatic {
		err = e.integrateScheduled(id, t.Commit, f)
	} else {
		err = gitstore.Integrate(e.root, id, t.Commit, f)
	}
	if err != nil {
		if !automatic && errors.Is(err, gitstore.ErrConflict) {
			if save := e.update(func(s *record) { s.Conflict = id; s.Commit = false; s.Push = false; s.LastError = err.Error() }); save != nil {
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
		if err != nil {
			if !hadNew {
				failures = append(failures, fmt.Errorf("%s: %w", p.Address, err))
			}
			continue
		}
		if err = e.integrate(ctx, p.ID, tip, []content.Peer{p}, false); err != nil {
			return fmt.Errorf("%s: %w", p.Address, err)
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
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", p.Address, err))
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
func (e *Engine) metadata(ctx context.Context) error {
	s := e.view()
	if s.Conflict != "" {
		return fmt.Errorf("resolve conflict for peer %s", s.Conflict)
	}
	if s.Fetch {
		if err := e.fetch(ctx); err != nil {
			return err
		}
		if err := e.update(func(s *record) { s.Fetch = false; s.LastError = "" }); err != nil {
			return err
		}
	}
	if e.view().Commit {
		if err := gitstore.Commit(e.root, "Update files and blob metadata"); err != nil {
			return err
		}
		if err := e.update(func(s *record) { s.Commit = false; s.Push = true }); err != nil {
			return err
		}
	}
	if e.view().Push {
		if err := e.publish(ctx); err != nil {
			return err
		}
		if err := e.update(func(s *record) { s.Push = false; s.LastError = "" }); err != nil {
			return err
		}
	}
	return nil
}
func (e *Engine) runMetadata(ctx context.Context) error {
	err := e.metadata(ctx)
	if err != nil {
		if save := e.update(func(s *record) { s.LastError = err.Error() }); save != nil {
			return errors.Join(err, save)
		}
	}
	return err
}
func (e *Engine) Tick(ctx context.Context) error {
	if err := e.lock(ctx); err != nil {
		return err
	}
	if e.view().Detached {
		e.unlock()
		return ErrDetached
	}
	var metaErr error
	if s := e.view(); s.Conflict == "" && (s.Fetch || s.Commit || s.Push) {
		metaErr = e.runMetadata(ctx)
	}
	maintenanceErr := e.maintenance(ctx, time.Now().UTC())
	e.unlock()
	var errs []error
	for _, j := range e.view().Jobs {
		if !j.Scheduled && (j.State == "queued" || j.State == "waiting" || j.State == "transferring") {
			if ctx.Err() != nil {
				break
			}
			if _, err := e.deliver(ctx, j.Path); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(append(errs, metaErr, maintenanceErr)...)
}
