package engine

import (
	"context"
	"errors"
	"fmt"
	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/gitstore"
	"slices"
)

func jobIndex(jobs []Job, path string) int {
	return slices.IndexFunc(jobs, func(j Job) bool { return j.Path == path })
}
func (e *Engine) queue(path string) error {
	blobs, err := catalog.List(e.root)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(blobs, func(b catalog.Blob) bool { return b.Path == path })
	if i < 0 {
		return fmt.Errorf("no committed blob at %q", path)
	}
	b := blobs[i]
	j := Job{Path: b.Path, CID: b.CID, Size: b.Size, State: "queued"}
	e.mu.Lock()
	active := e.cancelJobs[path] != nil
	e.mu.Unlock()
	if active {
		return errors.New("transfer already in progress")
	}
	return e.update(func(s *record) {
		k := jobIndex(s.Jobs, path)
		if k < 0 {
			s.Jobs = append(s.Jobs, j)
		} else {
			s.Jobs[k] = j
		}
	})
}
func (e *Engine) jobAction(action, path string) error {
	if err := e.lock(context.Background()); err != nil {
		return err
	}
	defer e.unlock()
	if jobIndex(e.view().Jobs, path) < 0 {
		return fmt.Errorf("no transfer for %q", path)
	}
	state := "queued"
	switch action {
	case "pause":
		state = "paused"
	case "cancel":
		state = "cancelled"
	}
	if err := e.update(func(s *record) { k := jobIndex(s.Jobs, path); s.Jobs[k].State = state; s.Jobs[k].Error = "" }); err != nil {
		return err
	}
	e.mu.Lock()
	if cancel := e.cancelJobs[path]; cancel != nil {
		cancel()
	}
	e.mu.Unlock()
	return nil
}
func (e *Engine) deliver(ctx context.Context, path string) (*bool, error) {
	// Register a single active writer for this path, including during simultaneous Tick and a manual pull.
	if err := e.lock(ctx); err != nil {
		return nil, err
	}
	s := e.view()
	i := jobIndex(s.Jobs, path)
	if i < 0 || s.Detached {
		e.unlock()
		return nil, nil
	}
	j := s.Jobs[i]
	if j.State == "received" && (j.ACKKnown || j.Acknowledged) {
		e.unlock()
		return &j.Acknowledged, nil
	}
	if j.State != "queued" && j.State != "transferring" && j.State != "waiting" {
		e.unlock()
		return nil, nil
	}
	e.mu.Lock()
	if e.cancelJobs[path] != nil {
		e.mu.Unlock()
		e.unlock()
		return nil, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	e.cancelJobs[path] = cancel
	e.mu.Unlock()
	stopHook := context.AfterFunc(e.serviceCtx, cancel)
	defer func() { stopHook(); cancel(); e.mu.Lock(); delete(e.cancelJobs, path); e.mu.Unlock() }()
	err := e.update(func(s *record) { s.Jobs[i].State = "transferring"; s.Jobs[i].Error = "" })
	e.unlock()
	if err != nil {
		return nil, err
	}
	b := catalog.Blob{Path: j.Path, CID: j.CID, Size: j.Size}
	err = catalog.Install(ctx, e.root, b, e.node, s.Peers)
	if lockErr := e.lock(context.Background()); lockErr != nil {
		return nil, errors.Join(err, lockErr)
	}
	defer e.unlock()
	current := e.view()
	k := jobIndex(current.Jobs, path)
	if k < 0 || current.Jobs[k].CID != j.CID || current.Jobs[k].State != "transferring" || current.Detached {
		return nil, nil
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
	if err = errors.Join(err, persist); err != nil {
		return nil, err
	}
	return &ack, nil
}
