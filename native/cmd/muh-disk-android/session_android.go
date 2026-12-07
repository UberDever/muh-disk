package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"time"

	"gioui.org/app"
	"gioui.org/layout"
	"gioui.org/widget"
	"github.com/UberDever/muh-disk/native/catalog"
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
	if err == nil {
		var parent *os.File
		parent, err = os.Open(filepath.Dir(dst))
		if err == nil {
			err = parent.Sync()
			parent.Close()
		}
	}
	return v, err
}

type outcome struct {
	destination, parent string
	view                uint64
	registry            bool

	mimeAction               string
	mimeRules                []string
	foundPeer, probeText     string
	savedInvite              string
	jobsUpdated, queuedFiles bool
	locations                places
	review                   bool
	changes                  []string
	session                  *session
	opened                   bool
	closed                   bool
	keepPage                 bool
	passive                  bool
	refreshed                bool
	status                   engine.Status
	text                     string
	err                      error
}

func (r outcome) logResult(history *eventHistory, root string) {
	kind, msg := logOK, r.text
	if r.err != nil {
		kind = logError
		if msg != "" {
			msg += "\n"
		}
		msg += r.err.Error()
	} else if msg == "" {
		switch {
		case r.review:
			msg = counted(len(r.changes), "local change")
		case r.closed:
			kind, msg = logDetail, "Repository deselected"
		default:
			kind, msg = logDetail, "Completed"
		}
	}
	if r.opened && r.err == nil && r.text == "Opened repository" {
		kind = logDetail
	}
	history.add(root, kind, msg)
}

func (p *panel) deliver(r outcome) {
	var stopped <-chan struct{}
	if r.session != nil && !r.registry && !r.closed && !r.opened {
		stopped = r.session.ctx.Done()
	}
	select {
	case p.results <- r:
		p.window.Invalidate()
	case <-p.viewDone:
	case <-p.repos().closing():
	case <-stopped:
	}
}

func (p *panel) shutdown() {
	p.view = 0
	deviceWindow.CompareAndSwap(p.window, nil)
	if p.viewDone != nil {
		close(p.viewDone)
	}
}

func (p *panel) open(root, name string, port int, create bool, destination, parent string) {
	ttl := "off"
	if create {
		var ok bool
		ttl, ok = p.ttlValue()
		if !ok {
			return
		}
	}
	p.busy = "Opening repository…"
	deliver := p.foregroundResult(root)
	go func() {
		p.repos().ops.Lock()
		defer p.repos().ops.Unlock()
		v, err := readPlaces()
		if err == nil && create {
			err = engine.CreateWithRegistry(root, name, port, ttl, v.Folders)
		}
		if err != nil {
			deliver(outcome{err: err})
			return
		}
		s, st, err := p.repos().open(root, notifyDeviceUI)
		if err != nil {
			deliver(outcome{err: err})
			return
		}
		known := slices.Contains(v.Folders, st.Root)
		v, err = remember(st.Root, "")
		if err != nil {
			if !known {
				p.repos().remove(st.Root)
			}
			deliver(outcome{err: err})
			return
		}
		// First enrollment starts the daemon while the Activity is visible.
		// Subsequent opens also wake it; a saved manual stop is respected.
		startErr := daemonOpen()
		msg := "Opened repository"
		if create {
			msg = "Created repository"
		}
		deliver(outcome{session: s, opened: true, status: st, locations: v, registry: true, destination: destination, parent: parent, text: msg, err: startErr})
	}()
}

// Deselecting or navigating to another repository never cancels its worker.
func (p *panel) closeRepo() {
	s := p.current
	if s == nil || p.busy != "" {
		return
	}
	p.busy = "Deselecting repository…"
	deliver := p.foregroundResult(s.root)
	go func() {
		p.repos().ops.Lock()
		defer p.repos().ops.Unlock()
		v, err := remember("", "")
		deliver(outcome{closed: err == nil, session: s, locations: v, registry: err == nil, err: err})
	}()
}

func (p *panel) forget(root string) {
	if p.busy != "" {
		return
	}
	p.busy = "Removing repository…"
	p.removeFolder(root, false)
}

func (p *panel) removeFolder(root string, detach bool) {
	deliver := p.foregroundResult(root)
	go func() {
		p.repos().ops.Lock()
		defer p.repos().ops.Unlock()
		v, err := readPlaces()
		if err != nil {
			deliver(outcome{err: err})
			return
		}
		entry := p.repos().get(root)
		if detach && entry.session != nil {
			entry.session.stopWorkers()
			if _, err := entry.session.repo.Do(context.Background(), "repo", "delete"); err != nil {
				p.repos().remove(root)
				reopened, st, openErr := p.repos().open(root, notifyDeviceUI)
				result := outcome{session: reopened, opened: reopened != nil, locations: v, registry: true, status: st, err: errors.Join(err, openErr), keepPage: true}
				if reopened == nil {
					result.closed, result.session = true, entry.session
				}
				deliver(result)
				return
			}
		}
		closeErr := p.repos().remove(root)
		selected := v.Selected
		if selected == root {
			selected = ""
		}
		v, err = remember(selected, root)
		msg := ""
		if err == nil {
			msg = "Removed repository from dashboard"
		}
		deliver(outcome{closed: entry.session != nil, session: entry.session, registry: err == nil, locations: v, text: msg, err: errors.Join(closeErr, err)})
	}()
}

func (p *panel) repairPort(root string, port int) {
	if p.busy != "" {
		return
	}
	p.busy = "Updating listener port…"
	deliver := p.foregroundResult(root)
	go func() {
		p.repos().ops.Lock()
		defer p.repos().ops.Unlock()
		v, err := readPlaces()
		if err != nil {
			deliver(outcome{err: err})
			return
		}
		previous := p.repos().get(root).session
		if err = p.repos().remove(root); err != nil {
			deliver(outcome{err: err})
			return
		}
		setErr := engine.SetListenPort(root, port, v.Folders)
		s, st, openErr := p.repos().open(root, notifyDeviceUI)
		result := outcome{registry: true, locations: v, err: errors.Join(setErr, openErr), keepPage: true}
		if result.err == nil {
			result.text = "Listen port updated. Share the new invitation with this repo’s peers."
		}
		if v.Selected == root {
			if s != nil {
				result.opened, result.session, result.status = true, s, st
			} else if previous != nil {
				result.closed, result.session = true, previous
			}
		}
		deliver(result)
	}()
}

// A reviewed commit belongs to the repository session, independent of the current view.
func (p *panel) startReviewedCommit(deletes, restores []string) bool {
	s := p.current
	if s == nil || !s.committing.CompareAndSwap(false, true) {
		return false
	}
	if !s.addWorker() {
		s.committing.Store(false)
		return false
	}
	events := &p.repos().events
	events.add(s.root, logDetail, "Commit requested · waiting to stage local files")
	go func() {
		defer s.workersDone.Done()
		defer notifyDeviceUI()
		defer s.committing.Store(false)
		if err := s.acquireService("Committing repository changes"); err != nil {
			events.add(s.root, logError, err.Error())
			return
		}
		defer func() {
			if err := s.releaseService(); err != nil {
				events.add(s.root, logError, err.Error())
			}
		}()
		ctx, cancel := context.WithCancel(s.ctx)
		defer cancel()
		go watchService(ctx, cancel)
		started := time.Now()
		phase := func(name string) {
			events.add(s.root, logDetail, name)
			notifyDeviceUI()
		}
		var last time.Time
		file := func(i, total int, path string) {
			events.add(s.root, logDetail, fmt.Sprintf("Inspecting %d/%d · %s", i, total, path))
			if time.Since(last) >= 3*time.Second || i == total {
				phase(fmt.Sprintf("Staging local files · %d/%d", i, total))
				last = time.Now()
			}
		}
		ctx = s.traced(ctx)
		msg, err := s.repo.CommitReviewed(ctx, deletes, restores, file, phase)
		if err != nil {
			if msg != "" {
				msg += "\n"
			}
			events.add(s.root, logError, fmt.Sprintf("After %s · %s%s", time.Since(started).Round(time.Millisecond), msg, err))
		} else {
			events.add(s.root, logOK, fmt.Sprintf("Finished in %s · %s", time.Since(started).Round(time.Millisecond), msg))
		}
		if err != nil && ctx.Err() == nil {
			if st, snapErr := s.repo.Snapshot(); snapErr == nil && hasWork(st) {
				continueWork(s, false)
			}
		}
	}()
	return true
}

func (p *panel) run(label string, background bool, args ...string) {
	p.runFor(p.current, label, background, args...)
}

func (p *panel) runFor(s *session, label string, background bool, args ...string) {
	if s == nil || p.busy != "" {
		return
	}
	if len(args) == 2 && args[0] == "repo" && args[1] == "delete" {
		p.busy = label
		p.removeFolder(s.root, true)
		return
	}
	if !s.addWorker() {
		return
	}
	if background {
		if err := s.acquireService(label); err != nil {
			s.workersDone.Done()
			p.feedback("Could not start background work: "+err.Error(), true)
			return
		}
	}
	root := p.state.Root
	rules := p.state.Rules
	ctx, cancel := context.WithCancel(s.ctx)
	p.interrupt, p.busy = cancel, label
	deliver := p.foregroundResult(s.root)
	go func() {
		defer s.workersDone.Done()
		defer cancel()
		if background {
			go watchService(ctx, cancel)
		}
		var msg string
		var err error
		isPull := len(args) >= 2 && args[0] == "blob" && args[1] == "pull"
		isJob := len(args) == 3 && args[0] == "job"
		if isPull || isJob {
			if isPull {
				msg, err = s.repo.QueuePull(ctx, args[2:]...)
			} else {
				msg, err = s.repo.QueueJob(ctx, args[1], args[2])
			}
			if background {
				if err == nil && ctx.Err() == nil && hasWork(engine.Status{Jobs: s.repo.TransferJobs()}) {
					continueWork(s, true)
				}
				err = errors.Join(err, s.releaseService())
			}
			deliver(outcome{session: s, jobsUpdated: true, queuedFiles: isPull && err == nil, text: msg, err: err})
			return
		}
		if len(args) == 2 && args[0] == "repo" && args[1] == "review" {
			changes, reviewErr := catalog.Changes(ctx, root, rules)
			for _, change := range changes {
				p.repos().events.add(s.root, logDetail, change)
			}
			deliver(outcome{session: s, review: true, changes: changes, err: reviewErr})
			return
		} else {
			msg, err = s.repo.Do(s.traced(ctx), args...)
			if err == nil && args[0] == "schedule" && args[1] != "show" {
				err = daemonWake()
			}
		}
		var savedInvite string
		if err == nil && len(args) == 3 && args[0] == "peer" && args[1] == "pair" {
			savedInvite = args[2]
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
			continueWork(s, false)
		}
		if background {
			err = errors.Join(err, s.releaseService())
		}
		deliver(outcome{session: s, status: status, refreshed: snapErr == nil, text: msg, err: err, mimeAction: mimeAction, mimeRules: mimeRules, savedInvite: savedInvite})
	}()
}

func (p *panel) accept(r outcome) {
	if r.passive {
		if p.refreshing == r.session {
			p.refreshing = nil
			if p.current == r.session {
				p.refreshError = ""
				if r.err != nil && !errors.Is(r.err, context.Canceled) {
					p.refreshError = r.err.Error()
				}
			}
		}
		if r.refreshed && p.current == r.session {
			p.state = r.status
			p.state.Jobs = r.session.repo.TransferJobs()
			if p.busy == "" && !p.hold && !r.session.onHold() && !p.repos().listenersPaused() && !r.session.retrying() && hasWork(p.state) {
				p.resumeWork()
			}
		}
		return
	}
	fresh := r.view == p.viewGeneration
	if r.view == p.busyView {
		p.busy, p.interrupt = "", nil
	}
	if r.registry {
		p.locations = r.locations
	}
	selected := r.session != nil && p.current == r.session
	if r.closed && selected {
		p.current, p.state = nil, engine.Status{}
		p.setRetentionMode(0)
		p.clearDecisions()
		p.goTo("home")
	}
	if r.opened && (fresh || (r.keepPage && p.state.Root == r.status.Root)) {
		p.refreshError = ""
		p.current, p.state = r.session, r.status
		p.hold = r.session.onHold()
		p.peer.SetText("")
		p.foundPeer, p.probeText = "", ""
		p.localRefresh = time.Time{}
		p.buttons = make(map[string]*widget.Clickable)
		p.clearDecisions()
		if r.keepPage {
			p.goTo(p.page)
		} else {
			p.enterPage(r.destination, r.parent)
		}
		p.device.SetText(r.status.Name)
	}
	if r.refreshed && selected {
		p.state = r.status
	}
	if r.jobsUpdated && selected {
		p.state.Jobs = r.session.repo.TransferJobs()
		p.nextJobPoll = time.Time{}
	}
	if !fresh || (r.session != nil && !selected && !r.opened && !r.registry) {
		return
	}
	if r.foundPeer != "" && selected {
		p.foundPeer, p.probeText = r.foundPeer, r.probeText
	}
	if r.savedInvite != "" && selected {
		input := strings.TrimSpace(p.peer.Text())
		if input == r.savedInvite || (r.savedInvite == p.foundPeer && input == p.probeText) {
			p.peer.SetText("")
		}
		p.foundPeer, p.probeText = "", ""
	}
	if r.queuedFiles && selected && p.page == "blobs" {
		p.chooseFiles = false
		p.scroll.Position = layout.Position{}
	}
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
	p.nextPoll = time.Now().Add(12 * time.Second)
	if r.opened {
		p.nextPoll = time.Now()
	}
}

func hasWork(status engine.Status) bool {
	conflict := slices.ContainsFunc(status.Pending, func(p string) bool { return strings.HasPrefix(p, "resolve ") })
	if !conflict && slices.ContainsFunc(status.Pending, func(p string) bool { return !strings.HasPrefix(p, "review incoming metadata") }) {
		return true
	}
	for _, job := range status.Jobs {
		if job.Scheduled {
			continue
		}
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
	if !s.addWorker() {
		p.refreshing = nil
		return
	}
	go func() {
		defer s.workersDone.Done()
		st, err := s.repo.Snapshot()
		p.deliver(outcome{session: s, passive: true, status: st, refreshed: err == nil, err: err})
	}()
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
func (p *panel) resumeWork() {
	p.nextPoll = time.Now().Add(12 * time.Second)
	s := p.current
	if err := s.acquireService("Resuming queued work…"); err != nil {
		p.hold = true
		p.feedback(err.Error(), true)
		return
	}
	p.hold = false
	s.serviceMu.Lock()
	s.held = false
	s.serviceMu.Unlock()
	continueWork(s, true)
	if err := s.releaseService(); err != nil {
		p.feedback(err.Error(), true)
	}
}

func continueWork(s *session, immediate bool) {
	s.serviceMu.Lock()
	if s.retryStop != nil || s.ctx.Err() != nil {
		if immediate && s.retryWake != nil {
			select {
			case s.retryWake <- struct{}{}:
			default:
			}
		}
		s.serviceMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	wake := make(chan struct{}, 1)
	s.retryStop, s.retryWake = cancel, wake
	s.workersDone.Add(1)
	if err := s.acquireService("Repository transfers"); err != nil {
		cancel()
		s.retryStop = nil
		s.retryWake = nil
		s.workersDone.Done()
		s.serviceMu.Unlock()
		return
	}
	s.serviceMu.Unlock()
	go func() {
		defer s.workersDone.Done()
		defer notifyDeviceUI()
		defer s.releaseService()
		defer cancel()
		go watchService(ctx, cancel)
		const interval = 15 * time.Second
		delay := interval
		if immediate {
			delay = 0
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
			case <-timer.C:
			case <-wake:
			}
			remaining := false
			if ctx.Err() == nil {
				s.withPass(ctx, func(ctx context.Context) { _ = s.repo.Tick(ctx) })
				st, err := s.repo.Snapshot()
				if err == nil {
					remaining = hasWork(st)
					notifyDeviceUI()
				}
			}
			// A new enqueue can wake this worker while its last snapshot is finishing.
			// Check the buffered wake and clear ownership under the same lock as enqueue.
			s.serviceMu.Lock()
			if ctx.Err() != nil || (!remaining && len(wake) == 0) {
				s.retryStop, s.retryWake = nil, nil
				s.serviceMu.Unlock()
				return
			}
			s.serviceMu.Unlock()
			timer.Reset(interval)
		}
	}()
}
