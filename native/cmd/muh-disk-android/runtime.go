package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/UberDever/muh-disk/native/engine"
)

// Android exposes one foreground service for the entire process. Every
// repository worker and foreground operation owns an independent reference.
type serviceGroup struct {
	mu    sync.Mutex
	count int
	begin func(string) error
	end   func() error
}

func (g *serviceGroup) acquire(label string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.count == 0 {
		if err := g.begin(label); err != nil {
			return err
		}
	}
	g.count++
	return nil
}
func (g *serviceGroup) release() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.count == 0 {
		return errors.New("foreground service has no active owner")
	}
	g.count--
	if g.count == 0 {
		return g.end()
	}
	return nil
}

type session struct {
	repo        *engine.Engine
	ctx         context.Context
	stop        context.CancelFunc
	root        string
	port        int
	group       *serviceGroup
	serviceMu   sync.Mutex
	retryStop   context.CancelFunc
	retryWake   chan struct{}
	workersDone sync.WaitGroup
	started     bool
	held        bool
}

func (s *session) addWorker() bool {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	if s.ctx.Err() != nil {
		return false
	}
	s.workersDone.Add(1)
	return true
}
func (s *session) stopWorkers() {
	s.serviceMu.Lock()
	s.stop()
	s.serviceMu.Unlock()
	s.workersDone.Wait()
}
func (s *session) close() error {
	s.stopWorkers()
	return s.repo.Close()
}
func (s *session) acquireService(label string) error { return s.group.acquire(label) }
func (s *session) releaseService() error             { return s.group.release() }
func (s *session) retrying() bool {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	return s.retryStop != nil
}
func (s *session) stopRetries() {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	s.held = true
	if s.retryStop != nil {
		s.retryStop()
	}
}

func (s *session) onHold() bool {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	return s.held
}

type repositoryEntry struct {
	session *session
	serving bool
	err     error
}

// ops serializes changes to enrollment, selected pointers, and engine
// lifetimes. mu only protects short snapshots used by the UI and listeners.
type repoRuntime struct {
	ops     sync.Mutex
	mu      sync.Mutex
	entries map[string]repositoryEntry
	done    chan struct{}
	closed  bool
	service serviceGroup
}

func (r *repoRuntime) closing() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done == nil {
		r.done = make(chan struct{})
	}
	return r.done
}

func (r *repoRuntime) get(root string) repositoryEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.entries[root]
}
func (r *repoRuntime) put(root string, v repositoryEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[string]repositoryEntry)
	}
	r.entries[root] = v
}
func (r *repoRuntime) info(root string) (int, string, bool) {
	e := r.get(root)
	port, problem := 0, ""
	if e.session != nil {
		port = e.session.port
	}
	if e.err != nil {
		problem = e.err.Error()
	}
	return port, problem, e.serving
}

// open is called with ops held. A listener failure is local to this repo;
// its worktree remains available for review, outgoing work and explicit repair.
func (r *repoRuntime) open(root string, onListenerChange func()) (*session, engine.Status, error) {
	select {
	case <-r.closing():
		return nil, engine.Status{}, errors.New("app closed")
	default:
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, engine.Status{}, err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		// Workers and listeners refer to this filesystem path. Drain the old
		// owner before keeping only the error in the visible registry.
		closeErr := r.remove(absolute)
		err = errors.Join(err, closeErr)
		r.put(root, repositoryEntry{err: err})
		return nil, engine.Status{}, err
	}
	if canonical != absolute && r.get(absolute).session != nil {
		if err := r.remove(absolute); err != nil {
			return nil, engine.Status{}, err
		}
	}
	entry := r.get(canonical)
	s := entry.session
	if s != nil && s.repo.CheckIdentity() != nil {
		if err := r.remove(canonical); err != nil {
			return nil, engine.Status{}, err
		}
		s = nil
		entry = repositoryEntry{}
	}
	if s == nil {
		repo, e := engine.Open(canonical)
		if e != nil {
			r.put(root, repositoryEntry{err: e})
			return nil, engine.Status{}, e
		}
		ctx, cancel := context.WithCancel(context.Background())
		s = &session{repo: repo, root: canonical, ctx: ctx, stop: cancel, group: &r.service}
	}
	st, err := s.repo.Snapshot()
	if err != nil {
		if entry.session == nil {
			s.close()
			entry.err = err
			r.put(root, entry)
		}
		return nil, engine.Status{}, err
	}
	if entry.session == nil {
		s.port = st.Port
		entry.session = s
		r.put(canonical, entry)
	}
	if !entry.serving {
		ln, e := s.repo.Listen(s.ctx)
		if e != nil {
			entry.err = e
			r.put(canonical, entry)
		} else {
			entry.serving = true
			entry.err = nil
			r.put(canonical, entry)
			s.workersDone.Add(1)
			go func() {
				defer s.workersDone.Done()
				err := s.repo.ServeListener(s.ctx, ln)
				r.mu.Lock()
				last := r.entries[canonical]
				if last.session == s {
					last.serving = false
					if s.ctx.Err() == nil && err != nil {
						last.err = fmt.Errorf("peer listener: %w", err)
					}
					r.entries[canonical] = last
				}
				r.mu.Unlock()
				if onListenerChange != nil {
					onListenerChange()
				}
			}()
		}
	}
	return s, st, nil
}

// remove closes only one repository. Other engines and the global foreground
// service continue as long as they still have owners.
func (r *repoRuntime) remove(root string) error {
	r.mu.Lock()
	entry := r.entries[root]
	delete(r.entries, root)
	r.mu.Unlock()
	if entry.session != nil {
		return entry.session.close()
	}
	return nil
}

func (r *repoRuntime) stopAll() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	if r.done == nil {
		r.done = make(chan struct{})
	}
	close(r.done)
	r.mu.Unlock()
	r.ops.Lock()
	defer r.ops.Unlock()
	r.mu.Lock()
	entries := r.entries
	r.entries = nil
	r.mu.Unlock()
	// Signal every repo before waiting for any single worker.
	for _, entry := range entries {
		if s := entry.session; s != nil {
			s.serviceMu.Lock()
			s.stop()
			s.serviceMu.Unlock()
		}
	}
	for _, entry := range entries {
		if entry.session != nil {
			entry.session.close()
		}
	}
}
