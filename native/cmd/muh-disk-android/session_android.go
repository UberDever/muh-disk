package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/UberDever/muh-disk/native/catalog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gioui.org/app"
	"gioui.org/widget"
	"github.com/UberDever/muh-disk/native/engine"
)

// The app-private catalog stores folder pointers only. Transfer state and the
// peer identity belong to the repository selected by the user.
type places struct {
	Selected string
	Folders  []string
}

func catalogFile() (string, error) {
	dir, err := app.DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "repositories.json"), nil
}
func readPlaces() (places, error) {
	var v places
	file, err := catalogFile()
	if err != nil {
		return v, err
	}
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	err = json.Unmarshal(b, &v)
	return v, err
}
func remember(selected, remove string) (places, error) {
	v, err := readPlaces()
	if err != nil {
		return v, err
	}
	v.Selected = selected
	if selected != "" && !slices.Contains(v.Folders, selected) {
		v.Folders = append(v.Folders, selected)
	}
	if remove != "" {
		v.Folders = slices.DeleteFunc(v.Folders, func(p string) bool { return p == remove })
	}
	slices.Sort(v.Folders)
	dst, err := catalogFile()
	if err != nil {
		return v, err
	}
	f, err := os.CreateTemp(filepath.Dir(dst), ".repositories-*")
	if err != nil {
		return v, err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(v); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), dst)
	}
	return v, err
}

type session struct {
	repo        *engine.Engine
	ctx         context.Context
	stop        context.CancelFunc
	served      chan struct{}
	serviceMu   sync.Mutex
	leases      int
	retryStop   context.CancelFunc
	workersDone sync.WaitGroup
}

type outcome struct {
	mimeAction           string
	mimeRules            []string
	maintenance          bool
	foundPeer, probeText string
	savedInvite          string
	locations            places
	review               bool
	changes              []string
	session              *session
	opened               bool
	closed               bool
	listener             bool
	passive              bool
	refreshed            bool
	status               engine.Status
	text                 string
	err                  error
}

func (p *panel) deliver(r outcome) {
	p.results <- r
	p.window.Invalidate()
}

func (p *panel) open(path, name string, port int, create bool) {
	ttl := "off"
	if create {
		var ok bool
		ttl, ok = p.ttlValue()
		if !ok {
			return
		}
	}
	p.busy = "Opening repository…"
	go func() {
		if create {
			if err := engine.CreateWithTTL(path, name, port, ttl); err != nil {
				p.deliver(outcome{err: err})
				return
			}
		}
		repo, err := engine.Open(path)
		if err != nil {
			p.deliver(outcome{err: err})
			return
		}
		status, err := repo.Snapshot()
		var places places
		if err == nil {
			places, err = remember(status.Root, "")
		}
		if err != nil {
			repo.Close()
			p.deliver(outcome{err: err})
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		s := &session{repo: repo, ctx: ctx, stop: cancel, served: make(chan struct{})}
		p.deliver(outcome{session: s, opened: true, status: status, locations: places})
		err = repo.Serve(ctx)
		close(s.served)
		if err != nil && ctx.Err() == nil {
			p.deliver(outcome{session: s, listener: true, err: fmt.Errorf("peer listener: %w", err)})
		}
	}()
}

func (p *panel) closeRepo() {
	s := p.current
	if s == nil || p.busy != "" {
		return
	}
	p.busy = "Closing repository…"
	go func() {
		s.stop()
		<-s.served
		s.workersDone.Wait()
		err := s.repo.Close()
		v, saveErr := remember("", "")
		p.deliver(outcome{session: s, closed: true, locations: v, err: errors.Join(err, saveErr)})
	}()
}

func (p *panel) run(label string, background bool, args ...string) {
	s := p.current
	if s == nil || p.busy != "" {
		return
	}
	if background {
		if err := s.acquireService(label); err != nil {
			p.message, p.failed = "Could not start background work: "+err.Error(), true
			return
		}
	}
	root := p.state.Root
	rules := p.state.Rules
	ctx, cancel := context.WithCancel(s.ctx)
	p.interrupt, p.busy, p.failed, p.message = cancel, label, false, ""
	go func() {
		defer cancel()
		if background {
			go watchService(ctx, cancel)
		}
		var msg string
		var err error
		if len(args) == 0 {
			err = s.repo.Tick(ctx)
		} else if len(args) == 2 && args[0] == "repo" && args[1] == "review" {
			changes, reviewErr := catalog.Changes(ctx, root, rules)
			p.deliver(outcome{session: s, review: true, changes: changes, err: reviewErr})
			return
		} else {
			msg, err = s.repo.Do(ctx, args...)
		}
		var savedInvite string
		if err == nil && len(args) == 3 && args[0] == "peer" && args[1] == "pair" {
			savedInvite = args[2]
		}
		deleting := len(args) == 2 && args[0] == "repo" && args[1] == "delete" && err == nil
		if deleting {
			s.stop()
			<-s.served
			s.workersDone.Wait()
			places, saveErr := remember("", root)
			err = errors.Join(s.repo.Close(), saveErr)
			if background {
				err = errors.Join(err, s.releaseService())
			}
			p.deliver(outcome{session: s, closed: true, text: msg, err: err, locations: places})
			return
		}
		var mimeAction string
		var mimeRules []string
		if len(args) >= 2 && args[0] == "mime" && err == nil {
			mimeAction = args[1]
			list := msg
			if mimeAction == "list" {
				msg = ""
			} else {
				list, err = s.repo.Do(ctx, "mime", "list")
			}
			mimeRules = strings.Fields(list)
		}
		status, snapErr := s.repo.Snapshot()
		err = errors.Join(err, snapErr)
		if background && ctx.Err() == nil && snapErr == nil && hasWork(status) {
			p.continueWork(s)
		}
		if background {
			err = errors.Join(err, s.releaseService())
		}
		p.deliver(outcome{session: s, status: status, refreshed: snapErr == nil, text: msg, err: err, mimeAction: mimeAction, mimeRules: mimeRules, savedInvite: savedInvite})
	}()
}

func (p *panel) accept(r outcome) {
	if r.passive {
		if r.maintenance && p.refreshing == r.session {
			p.refreshing = nil
			if p.current == r.session {
				p.maintenanceError = ""
				if r.err != nil && !errors.Is(r.err, context.Canceled) {
					p.maintenanceError = r.err.Error()
				}
			}
		}
		if r.refreshed && p.current == r.session {
			p.state = r.status
		}
		return
	}
	if r.listener {
		if p.current == r.session {
			p.message, p.failed = r.err.Error(), true
		}
		return
	}
	p.busy, p.interrupt = "", nil
	if r.foundPeer != "" && p.current == r.session {
		p.foundPeer, p.probeText = r.foundPeer, r.probeText
	}
	if r.savedInvite != "" && p.current == r.session {
		input := strings.TrimSpace(p.peer.Text())
		if input == r.savedInvite || (r.savedInvite == p.foundPeer && input == p.probeText) {
			p.peer.SetText("")
		}
		p.foundPeer, p.probeText = "", ""
	}
	if r.closed {
		p.current, p.state, p.page = nil, engine.Status{}, "home"
		p.setRetentionMode(0)
		p.deleteArmed = false
		p.locations = r.locations
		p.clearDecisions()
	}
	if r.opened {
		p.maintenanceError = ""
		p.current, p.state = r.session, r.status
		p.locations = r.locations
		p.hold = false
		p.peer.SetText("")
		p.foundPeer, p.probeText = "", ""
		p.localRefresh = time.Time{}
		p.buttons = make(map[string]*widget.Clickable)
		p.clearDecisions()
		p.goTo("repo")
		p.device.SetText(r.status.Name)
	}
	if r.refreshed && p.current == r.session {
		p.state = r.status
	}
	p.message, p.failed = r.text, r.err != nil
	if r.mimeAction != "" && r.err == nil && p.current == r.session {
		p.mimeList = r.mimeRules
		if r.mimeAction != "list" {
			p.editingMIME = ""
			p.mime.SetText("")
		}
	}
	if r.review {
		p.clearDecisions()
		p.reviewed = r.err == nil
		for _, change := range r.changes {
			group, path, ok := strings.Cut(change, "	")
			if !ok {
				continue
			}
			switch group {
			case "missing":
				p.choices = append(p.choices, &decision{path: path, flag: "--delete"})
			case "restored":
				p.choices = append(p.choices, &decision{path: path, flag: "--restore"})
			default:
				p.reviewLines = append(p.reviewLines, group+" · "+path)
			}
		}
	}
	if r.err != nil {
		if len(p.message) > 0 {
			p.message += "\n"
		}
		p.message += r.err.Error()
	}
	p.nextPoll = time.Now().Add(12 * time.Second)
	if r.opened {
		p.nextPoll = time.Now()
	}
}

func hasWork(status engine.Status) bool {
	conflict := slices.ContainsFunc(status.Pending, func(p string) bool { return strings.HasPrefix(p, "resolve ") })
	if len(status.Pending) > 0 && !conflict {
		return true
	}
	for _, job := range status.Jobs {
		switch job.State {
		case "queued", "transferring", "waiting":
			return true
		}
	}
	return false
}

func (p *panel) refresh() {
	s := p.current
	p.nextPoll = time.Now().Add(12 * time.Second)
	if p.refreshing == s {
		return
	}
	p.refreshing = s
	s.workersDone.Add(1)
	go func() {
		defer s.workersDone.Done()
		maintenanceErr := s.repo.Maintain(s.ctx)
		st, err := s.repo.Snapshot()
		p.deliver(outcome{session: s, passive: true, maintenance: true, status: st, refreshed: err == nil, err: errors.Join(maintenanceErr, err)})
	}()
}

// The retry loop owns a foreground-service lease independently of the activity
// and keeps the UI free for a new commit or a pause while a peer is offline.
func (s *session) acquireService(label string) error {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	if s.leases == 0 {
		if err := beginService(label); err != nil {
			return err
		}
	}
	s.leases++
	return nil
}
func (s *session) releaseService() error {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	s.leases--
	if s.leases == 0 {
		return finishService()
	}
	return nil
}
func (s *session) retrying() bool {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	return s.retryStop != nil
}
func (s *session) stopRetries() {
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	if s.retryStop != nil {
		s.retryStop()
	}
}
func watchService(ctx context.Context, cancel context.CancelFunc) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			active, err := serviceActive()
			if err != nil || !active {
				cancel()
				return
			}
		}
	}
}
func (p *panel) continueWork(s *session) {
	s.serviceMu.Lock()
	if s.retryStop != nil || s.ctx.Err() != nil {
		s.serviceMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.retryStop = cancel
	s.workersDone.Add(1)
	s.leases++ // hand off the existing foreground-service lease
	s.serviceMu.Unlock()
	go func() {
		defer s.workersDone.Done()
		defer func() {
			cancel()
			s.serviceMu.Lock()
			s.retryStop = nil
			s.serviceMu.Unlock()
			_ = s.releaseService()
			p.window.Invalidate()
		}()
		go watchService(ctx, cancel)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = s.repo.Tick(ctx)
				st, err := s.repo.Snapshot()
				if err != nil {
					return
				}
				// The screen may be asleep for hours. Never block the worker
				// on delivering a transient view update to the activity.
				select {
				case p.results <- outcome{session: s, passive: true, status: st, refreshed: true}:
					p.window.Invalidate()
				default:
				}
				if !hasWork(st) {
					return
				}
			}
		}
	}()
}
