package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync"

	"time"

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
	submitted   chan struct{} // Last save requested by an Activity.
	events      *eventHistory
	repo        *engine.Engine
	ctx         context.Context
	stop        context.CancelFunc
	root        string
	port        int
	group       *serviceGroup
	serviceMu   sync.Mutex
	retryStop   context.CancelFunc
	retryWake   chan struct{}
	blobRetry   time.Duration
	workersDone sync.WaitGroup
	passOnce    sync.Once
	pass        chan struct{}
	held        bool
	workIssue   string
}

// A foreground retry and an Android wakeup may target the same repository.
func (s *session) withPass(ctx context.Context, fn func(context.Context)) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	s.passOnce.Do(func() { s.pass = make(chan struct{}, 1) })
	select {
	case s.pass <- struct{}{}:
		defer func() { <-s.pass }()
	case <-ctx.Done():
		return
	}
	if ctx.Err() == nil {
		recordChanges := s.logPass()
		defer recordChanges()
		fn(s.traced(ctx))
	}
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

// Keep the metadata retry deadline. Back off when the only work left is
// waiting for a blob source. A new user request can wake the worker early.
func (s *session) nextWorkDelay() time.Duration {
	const first = 15 * time.Second
	pending := s.repo.HasBackgroundWork()
	var blobWaiting bool
	var other time.Duration
	if pending {
		for _, j := range s.repo.RepositoryJobs() {
			switch {
			case j.Metadata != "" && !j.RetryAt.IsZero():
				other = sooner(other, max(time.Until(j.RetryAt), time.Second))
			case j.Scheduled:
				continue
			case j.Metadata == "" && j.State == "waiting":
				blobWaiting = true
			case j.State == "queued" || j.State == "transferring":
				other = sooner(other, first)
			}
		}
	}
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	if !blobWaiting {
		s.blobRetry = 0
		if pending && other == 0 {
			return first
		}
		return other
	}
	s.blobRetry = min(max(first, 2*s.blobRetry), 15*time.Minute)
	return sooner(other, s.blobRetry)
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
	session        *session
	serving        bool
	cancelListener context.CancelFunc
	listenerDone   chan struct{}
	err            error
}

// ops serializes changes to enrollment, selected pointers, and engine
// lifetimes. mu only protects short snapshots used by the UI and listeners.
type repoRuntime struct {
	events       eventHistory
	ops          sync.Mutex
	mu           sync.Mutex
	entries      map[string]repositoryEntry
	done         chan struct{}
	closed       bool
	paused       bool
	clock        func() time.Time
	scheduleWake func()
	service      serviceGroup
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
	if old := r.entries[root].err; v.err != nil && (old == nil || old.Error() != v.err.Error()) {
		r.events.add(root, logError, v.err.Error())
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
		if r.get(absolute).session != nil {
			err = errors.Join(err, r.remove(absolute))
		}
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
		if r.clock != nil {
			repo.SetScheduleClock(r.clock)
		}

		ctx, cancel := context.WithCancel(context.Background())
		s = &session{events: &r.events, repo: repo, root: canonical, ctx: ctx, stop: cancel, group: &r.service}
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
	if !r.listenersPaused() && !entry.serving {
		ln, err := s.repo.Listen(s.ctx)
		if err != nil {
			entry.err = err
			r.put(canonical, entry)
		} else {
			r.startListener(entry, ln, onListenerChange)
		}
	}
	return s, st, nil
}

// startListener takes ownership of ln with ops held. The service and the
// arrival worker drain together before another listener reuses this entry.
func (r *repoRuntime) startListener(entry repositoryEntry, ln net.Listener, onListenerChange func()) {
	s := entry.session
	listenCtx, cancel := context.WithCancel(s.ctx)
	done := make(chan struct{})
	arrivals := make(chan struct{}, 1)
	pulse := func() {
		select {
		case arrivals <- struct{}{}:
		default:
		}
	}
	s.repo.SetScheduleWake(func() {
		pulse()
		if r.scheduleWake != nil {
			r.scheduleWake()
		}
	})
	pulse()
	entry.cancelListener, entry.listenerDone = cancel, done
	entry.serving = true
	entry.err = nil
	r.put(s.root, entry)
	s.workersDone.Add(1)
	go func() {
		defer s.workersDone.Done()
		defer close(done)
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			for {
				select {
				case <-listenCtx.Done():
					return
				case <-arrivals:
					if s.onHold() {
						continue
					}
					count, err := s.repo.ReceivePublished(s.traced(listenCtx))
					if listenCtx.Err() != nil {
						return
					}
					if err != nil {
						r.events.add(s.root, logError, err.Error())
					}
					if count != 0 {
						r.events.add(s.root, logOK, fmt.Sprintf("Integrated incoming metadata from %d peer(s)", count))
					}
					if onListenerChange != nil {
						onListenerChange()
					}
				}
			}
		}()
		err := s.repo.ServeListener(listenCtx, ln)
		if listenCtx.Err() != nil {
			err = nil // The owner intentionally suspended or closed this listener.
		}
		cancel()
		<-drained
		r.mu.Lock()
		last := r.entries[s.root]
		if last.session == s && last.listenerDone == done {
			last.serving = false
			last.cancelListener, last.listenerDone = nil, nil
			if err != nil {
				last.err = fmt.Errorf("peer listener: %w", err)
				r.events.add(s.root, logError, last.err.Error())
			}
			r.entries[s.root] = last
		}
		r.mu.Unlock()
		if onListenerChange != nil {
			onListenerChange()
		}
	}()
}

// A foreground service wake restores the registry even in a fresh process with
// no Activity. Work runs independently across repositories and serially per repo.
func (r *repoRuntime) cycle(ctx context.Context, enrolled func() ([]string, error), now time.Time, lanContext func(context.Context) (context.Context, error), notify func()) ([]engine.ScheduleStatus, time.Duration, error) {
	r.ops.Lock()
	// Forget and detach update the registry under this lock. Read after acquiring
	// it so a wake that was already queued cannot reopen a forgotten folder.
	roots, err := enrolled()
	if err != nil {
		r.ops.Unlock()
		return nil, 0, err
	}
	r.mu.Lock()
	r.paused = false
	r.mu.Unlock()
	var sessions []*session
	var retry time.Duration
	for _, root := range roots {
		if ctx.Err() != nil {
			break
		}
		entry := r.get(root)
		s := entry.session
		if s == nil || !entry.serving || s.repo.CheckIdentity() != nil {
			var err error
			s, _, err = r.open(root, notify)
			if err != nil || !r.get(root).serving {
				retry = 15 * time.Minute
			}
			if err != nil {
				continue
			}
		}
		if s.addWorker() {
			sessions = append(sessions, s)
		}
	}
	r.ops.Unlock()
	notify()

	schedules := make([]engine.ScheduleStatus, len(sessions))
	delays := make([]time.Duration, len(sessions))
	var passes sync.WaitGroup
	for i, s := range sessions {
		passes.Add(1)
		go func() {
			defer passes.Done()
			defer s.workersDone.Done()
			s.serviceMu.Lock()
			if s.retryWake != nil && !s.held {
				select {
				case s.retryWake <- struct{}{}:
				default:
				}
			}
			s.serviceMu.Unlock()
			s.withPass(ctx, func(ctx context.Context) {
				// Platform errors return a scoped, empty LAN. The engine
				// records a due schedule as waiting for an eligible peer.
				var issue error
				if status := s.repo.ScheduleStatus(); status.Due(now) || status.Finishing {
					local, networkErr := lanContext(ctx)
					issue = errors.Join(networkErr, s.repo.RunScheduled(local, now))
				}
				if ctx.Err() == nil && !s.onHold() && !s.retrying() {
					issue = errors.Join(issue, s.repo.Tick(ctx))
					delays[i] = s.nextWorkDelay()
					next, err := s.repo.NextRetentionCheck(time.Now())
					issue = errors.Join(issue, err)
					if !next.IsZero() {
						delays[i] = sooner(delays[i], max(time.Until(next), time.Second))
					}
					if issue != nil {
						delays[i] = sooner(delays[i], 15*time.Minute)
					}
				}
				if ctx.Err() == nil {
					s.serviceMu.Lock()
					if issue == nil {
						s.workIssue = ""
					} else if message := issue.Error(); message != s.workIssue {
						s.workIssue = message
						r.events.add(s.root, logError, message)
					}
					s.serviceMu.Unlock()
				}
			})
			schedules[i] = s.repo.ScheduleStatus()
		}()
	}
	passes.Wait()
	notify()
	for _, delay := range delays {
		retry = sooner(retry, delay)
	}
	return schedules, retry, nil
}

func (r *repoRuntime) listenersPaused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused
}

// Leave the worktrees open for browsing while stopping every network listener.
func (r *repoRuntime) suspend() {
	r.ops.Lock()
	defer r.ops.Unlock()
	r.mu.Lock()
	r.paused = true
	var listeners []chan struct{}
	var sessions []*session
	for _, entry := range r.entries {
		if entry.cancelListener != nil {
			entry.cancelListener()
			listeners = append(listeners, entry.listenerDone)
		}
		if entry.session != nil {
			sessions = append(sessions, entry.session)
		}
	}
	r.mu.Unlock()
	for _, s := range sessions {
		s.serviceMu.Lock()
		if s.retryStop != nil {
			s.retryStop()
		}
		s.serviceMu.Unlock()
	}
	for _, done := range listeners {
		<-done
	}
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
