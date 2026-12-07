package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"time"

	"gioui.org/app"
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
	removePath          string
	preparedRemoval     *catalog.LocalRemoval
	blobTag             string
	blobs               []catalog.Blob
	destination, parent string
	view                uint64
	registry            bool

	mimeAction           string
	mimeRules            []string
	foundPeer, probeText string
	savedInvite          string
	jobsUpdated          bool
	locations            places
	review               bool
	removals             map[string]catalog.LocalRemoval
	reviewFailed         bool
	changes              []string
	session              *session
	opened               bool
	closed               bool
	keepPage             bool
	passive              bool
	refreshed            bool
	status               engine.Status
	text                 string
	err                  error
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
		case r.preparedRemoval != nil:
			kind, msg = logDetail, "Ready to confirm local removal · "+r.removePath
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

// Keep the service alive from the tap until the retry worker takes ownership.
func (p *panel) queueButton(s *session, label string, request engine.WorkRequest) bool {
	if !s.addWorker() {
		return false
	}
	if err := s.acquireService(label); err != nil {
		s.workersDone.Done()
		p.feedback("Could not start background work: "+err.Error(), true)
		return false
	}
	// Only submissions are ordered here. The engine executes the saved requests
	// separately, so a slow peer never holds a later tap in the window.
	s.serviceMu.Lock()
	previous := s.submitted
	saved := make(chan struct{})
	s.submitted = saved
	s.serviceMu.Unlock()
	s.events.add(s.root, logInfo, label+" requested")
	go func() {
		defer s.workersDone.Done()
		defer notifyDeviceUI()
		defer s.releaseService()
		defer close(saved)
		if previous != nil {
			<-previous
		}
		if err := s.repo.QueueWork(request); err != nil {
			s.events.add(s.root, logError, "Could not queue "+label+": "+err.Error())
			return
		}
		s.serviceMu.Lock()
		s.held = false
		s.serviceMu.Unlock()
		continueWork(s, true)
	}()
	p.hold = false
	return true
}

func (p *panel) run(label string, background bool, args ...string) {
	p.runFor(p.current, label, background, args...)
}

func (p *panel) runFor(s *session, label string, background bool, args ...string) {
	if s == nil || p.busy != "" {
		return
	}
	if background && len(args) >= 2 {
		switch {
		case args[0] == "repo" && (args[1] == "sync" || args[1] == "fetch" || args[1] == "push"):
			p.queueButton(s, label, engine.WorkRequest{Action: args[1]})
			return
		case args[0] == "blob" && args[1] == "pull":
			p.queueButton(s, label, engine.WorkRequest{Action: "pull", Selectors: slices.Clone(args[2:])})
			return
		}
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
		isJob := len(args) == 3 && args[0] == "job"
		if isJob {
			msg, err = s.repo.QueueJob(ctx, args[1], args[2])
			if background {
				if err == nil && ctx.Err() == nil && hasWork(engine.Status{Jobs: s.repo.TransferJobs()}) {
					continueWork(s, true)
				}
				err = errors.Join(err, s.releaseService())
			}
			deliver(outcome{session: s, jobsUpdated: true, text: msg, err: err})
			return
		}
		if len(args) == 2 && args[0] == "repo" && args[1] == "review" {
			deliver(reviewResult(ctx, s))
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

func reviewResult(ctx context.Context, s *session) outcome {
	changes, removals, err := s.repo.ReviewFiles(ctx)
	for _, change := range changes {
		s.events.add(s.root, logDetail, change)
	}
	return outcome{session: s, review: true, changes: changes, removals: removals, err: err, reviewFailed: err != nil}
}

func (p *panel) prepareRemoval(path string) {
	candidate, ok := p.removals[path]
	s := p.current
	if !ok || p.busy != "" || s == nil || !s.addWorker() {
		return
	}
	p.removeArmed = ""
	p.preparedRemoval = nil
	ctx, cancel := context.WithCancel(s.ctx)
	p.interrupt, p.busy = cancel, "Checking local file · "+path
	deliver := p.foregroundResult(s.root)
	go func() {
		defer cancel()
		defer s.workersDone.Done()
		prepared, err := s.repo.PrepareLocalRemoval(ctx, candidate)
		if err != nil {
			r := reviewResult(ctx, s)
			r.err = errors.Join(err, r.err)
			deliver(r)
			return
		}
		deliver(outcome{session: s, removePath: path, preparedRemoval: &prepared})
	}()
}

func (p *panel) removeReviewed(path string) {
	s := p.current
	if p.preparedRemoval == nil || p.removeArmed != path || p.busy != "" || s == nil || !s.addWorker() {
		return
	}
	candidate := *p.preparedRemoval
	p.removeArmed = ""
	p.preparedRemoval = nil
	ctx, cancel := context.WithCancel(s.ctx)
	p.interrupt, p.busy = cancel, "Deleting local file · "+path
	deliver := p.foregroundResult(s.root)
	go func() {
		defer cancel()
		defer s.workersDone.Done()
		deleteErr := s.repo.RemoveFromDevice(ctx, candidate)
		r := reviewResult(ctx, s)
		if deleteErr == nil {
			r.text = "Deleted from this device · " + path
		}
		r.err = errors.Join(deleteErr, r.err)
		deliver(r)
	}()
}

func (p *panel) accept(r outcome) {
	if r.passive {
		if p.refreshing == r.session {
			p.refreshing = nil
		}
		if p.current != r.session {
			return
		}
		if (p.page == "blobs" || r.blobTag != "") && (p.page != "blobs" || r.view != p.viewGeneration || r.blobTag != p.blobTag) {
			// An earlier page or filter finished first. Read the current view next.
			p.nextPoll = time.Time{}
			return
		}
		p.refreshError = ""
		if r.err != nil && !errors.Is(r.err, context.Canceled) {
			p.refreshError = r.err.Error()
		}
		if r.blobTag != "" {
			p.listedBlobs = r.blobs
			p.blobsLoaded = r.err == nil
		}
		if r.refreshed {
			p.state = r.status
			p.state.Jobs = r.session.repo.TransferJobs()
		}
		if (r.blobTag != "" || r.refreshed) && p.busy == "" && !p.hold && !r.session.onHold() && !p.repos().listenersPaused() && !r.session.retrying() && r.session.repo.HasBackgroundWork() {
			p.resumeWork()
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

	if r.mimeAction != "" && r.err == nil && p.current == r.session {
		p.mimeList = r.mimeRules
		if r.mimeAction != "list" {
			p.editingMIME = ""
			p.mime.SetText("")
		}
	}
	if r.preparedRemoval != nil && p.page == "review" && selected {
		p.removeArmed = r.removePath
		p.preparedRemoval = r.preparedRemoval
	}
	if r.review {
		p.applyReview(r)
	}
	p.nextPoll = time.Now().Add(12 * time.Second)
	if r.opened {
		p.nextPoll = time.Now()
	}
}

func (p *panel) applyReview(r outcome) {
	type key struct{ flag, path string }
	selected := map[key]bool{}
	for _, d := range p.choices {
		if prior, ok := p.removals[d.path]; ok && r.removals[d.path] != prior {
			continue
		}
		selected[key{d.flag, d.path}] = d.selected.Value
	}
	p.clearDecisions()
	p.reviewed = !r.reviewFailed
	p.removals = r.removals
	for _, line := range r.changes {
		kind, path, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		var flag string
		switch kind {
		case "missing":
			flag = "--delete"
		case "restored":
			flag = "--restore"
		default:
			p.reviewLines = append(p.reviewLines, line)
			continue
		}
		d := &decision{path: path, flag: flag}
		d.selected.Value = selected[key{flag, path}]
		p.choices = append(p.choices, d)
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
	tag := ""
	if p.page == "blobs" {
		tag = p.blobTag
	}
	view := p.viewGeneration
	go func() {
		defer s.workersDone.Done()
		if tag != "" {
			blobs, err := s.repo.ListBlobs(s.ctx, tag)
			p.deliver(outcome{session: s, view: view, passive: true, blobTag: tag, blobs: blobs, err: err})
			return
		}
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
				s.withPass(ctx, func(ctx context.Context) {
					if err := s.repo.Tick(ctx); err != nil && ctx.Err() == nil {
						s.serviceMu.Lock()
						if err.Error() != s.workIssue {
							s.events.add(s.root, logError, err.Error())
						}
						s.workIssue = err.Error()
						s.serviceMu.Unlock()
					} else if err == nil {
						s.serviceMu.Lock()
						s.workIssue = ""
						s.serviceMu.Unlock()
					}
				})
				remaining = s.repo.HasBackgroundWork()
				notifyDeviceUI()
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
