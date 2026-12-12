package replica

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	probeTimeout  = 2 * time.Second
	probeInterval = 30 * time.Second
	checkoutWait  = 30 * time.Second
	// A mismatched Git exchange or a checkout making no observable progress
	// must eventually release a job, even if its partner never finishes.
	stalledCheckout = 5 * time.Minute
	legacyBlobGrace = 15 * time.Second
)

type peerWakeState struct {
	mu         sync.Mutex
	changed    chan struct{}
	window     *peerWindow
	failedHead string
	failure    error
	workers    int
	progress   uint64
}

type peerWindow struct {
	ctx         context.Context
	cancel      context.CancelFunc
	active      bool
	discovering bool
	manual      bool
	peers       map[string]*windowPeer
}
type windowContextKey struct{}

type windowPeer struct {
	Peer
	online, initiate, attempted bool
	incoming                    int
	exchanged                   bool
	agreed                      bool
	target                      string
	// A later Git publication supersedes a wait for the former HEAD.
	targetCtx    context.Context
	cancelTarget context.CancelFunc
	settled      bool
	waitErr      error
	verified     bool
	checkpoint   string
	scheduled    bool
	reported     bool
	reportedHead string
	lastBlock    time.Time
	sending      int
	legacy       bool
}

func (s *peerWakeState) listenLocked() <-chan struct{} {
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

func (s *peerWakeState) notifyLocked() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

func (s *peerWakeState) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifyLocked()
}

func (s *peerWakeState) fail(head string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil && s.failure == nil {
		return
	}
	s.failedHead, s.failure = head, err
	s.notifyLocked()
}
func (s *peerWakeState) startWork() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workers++
}
func (s *peerWakeState) endWork() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workers--
	s.notifyLocked()
}

func (r *Repo) newWindowLocked() *peerWindow {
	ctx, cancel := context.WithCancel(r.ctx)
	w := &peerWindow{ctx: ctx, cancel: cancel, discovering: true, peers: make(map[string]*windowPeer)}
	w.ctx = context.WithValue(ctx, windowContextKey{}, w)
	for _, p := range r.Config().Peers {
		w.peers[p.ID] = &windowPeer{Peer: p}
	}
	r.peerWake.window = w
	return w
}

// Some due repositories may already be listening while the job opens others.
func (r *Repo) primeScheduled() {
	r.peerWake.mu.Lock()
	defer r.peerWake.mu.Unlock()
	r.newWindowLocked()
}

func (s *peerWakeState) peerLocked(id string) *windowPeer {
	if s.window != nil {
		return s.window.peers[id]
	}
	return nil
}

func (r *Repo) matchLocked(p *windowPeer, target string) {
	s := &r.peerWake
	if p.exchanged && target == p.target {
		return
	}
	if p.cancelTarget != nil {
		p.cancelTarget()
	}
	p.exchanged, p.target, p.settled, p.waitErr = true, target, false, nil
	p.agreed = false
	p.targetCtx, p.cancelTarget = context.WithCancel(s.window.ctx)
	ctx := p.targetCtx
	go func() {
		err := r.waitPeerCheckout(ctx, p, target)
		s.mu.Lock()
		defer s.mu.Unlock()
		if p.targetCtx == ctx {
			p.settled, p.waitErr = true, err
			if err == nil {
				p.agreed = true
			}
			s.notifyLocked()
		}
	}()
	s.notifyLocked()
}

func (r *Repo) checkoutStatusLocked() (head, checkpoint, status string) {
	head, checkpoint = r.Heads()
	switch {
	case !r.checkoutPending(head, checkpoint):
		status = "ready"
	case r.peerWake.workers > 0:
		status = "working"
	case r.peerWake.failedHead == head && r.peerWake.failure != nil:
		status = "failed"
	default:
		status = "pending"
	}
	return
}

func (r *Repo) writeCheckoutHeader(h http.Header) {
	r.peerWake.mu.Lock()
	defer r.peerWake.mu.Unlock()
	_, checkpoint, status := r.checkoutStatusLocked()
	h.Set("Muh-Checkpoint", checkpoint)
	h.Set("Muh-Checkout", status)
	if r.peerWake.window != nil {
		h.Set("Muh-Window", "1")
	}
}

func (s *peerWakeState) observeCheckout(id string, h http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.peerLocked(id); p != nil {
		p.scheduled = p.scheduled || h.Get("Muh-Window") == "1"
		if h.Get("Muh-Checkout") != "ready" {
			return
		}
		checkpoint := h.Get("Muh-Checkpoint")
		if !p.verified || p.checkpoint != checkpoint {
			p.verified, p.checkpoint = true, checkpoint
			if p.exchanged && p.target == checkpoint {
				p.waitErr = nil
			}
			s.notifyLocked()
		}
	}
}

func (s *peerWakeState) reportedCheckout(id string, h http.Header) {
	if h.Get("Muh-Checkout") == "ready" {
		s.mu.Lock()
		defer s.mu.Unlock()
		if p := s.peerLocked(id); p != nil {
			p.reported, p.reportedHead = true, h.Get("Muh-Checkpoint")
		}
	}
}

// serve requires exactly one paired client certificate on every connection.
func clientID(q *http.Request) string { return digest(q.TLS.PeerCertificates[0].Raw) }

func (r *Repo) incomingGit(q *http.Request) func(string, bool) {
	s := &r.peerWake
	s.mu.Lock()
	p := s.peerLocked(clientID(q))
	if p != nil {
		p.online = true
		p.incoming++
		s.notifyLocked()
	}
	s.mu.Unlock()
	if p == nil {
		return func(string, bool) {}
	}
	s.observeCheckout(p.ID, q.Header)
	return func(head string, ok bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		p.incoming--
		if s.peerLocked(p.ID) == p && ok {
			current, _ := r.Heads()
			if !p.exchanged || current == head {
				r.matchLocked(p, head)
				if q.Method == "POST" || q.Header.Get("Muh-Head") == head {
					p.agreed = true
				}
			}
		}
		s.notifyLocked()
	}
}

func (r *Repo) servingBlock(q *http.Request) func() {
	s := &r.peerWake
	s.mu.Lock()
	p := s.peerLocked(clientID(q))
	if p != nil {
		p.sending++
	}
	s.mu.Unlock()
	if p == nil {
		return func() {}
	}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		p.sending--
		p.lastBlock = time.Now()
		if p.legacy {
			s.notifyLocked()
		}
	}
}

func (r *Repo) serveTip(w http.ResponseWriter, q *http.Request) {
	s := &r.peerWake
	id := clientID(q)
	s.observeCheckout(id, q.Header)
	query := q.URL.Query()
	if query.Has("discover") {
		r.event("detail", "Received scheduled probe from "+q.RemoteAddr+" · "+id)
	}
	want := q.Header.Get("Muh-Head")
	s.mu.Lock()
	p := s.peerLocked(id)
	if p != nil && query.Has("discover") {
		p.online = true
		// If both devices woke, just one integrates independently authored
		// commits. A late discovery can elect the earlier listener as well.
		if s.window.discovering && r.ID < id {
			p.initiate = true
			w.Header().Set("Muh-Initiator", r.ID)
		}
		s.notifyLocked()
	}
	s.mu.Unlock()

	wait := query.Has("wait")
	var timer <-chan time.Time
	if wait {
		if p != nil {
			s.mu.Lock()
			p.incoming++
			s.mu.Unlock()
			defer func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				p.incoming--
				s.notifyLocked()
			}()
		}
		t := time.NewTimer(checkoutWait)
		defer t.Stop()
		timer = t.C
	}
	for {
		s.mu.Lock()
		head, old, status := r.checkoutStatusLocked()
		if wait && p != nil && s.peerLocked(id) == p && want == head {
			r.matchLocked(p, head)
			if !p.agreed {
				p.agreed = true
				s.notifyLocked()
			}
		}
		if wait && head != want && r.Conflict() {
			status = "failed"
		}
		if !wait || status == "failed" || (head == want && status == "ready") {
			w.Header().Set("Muh-Head", head)
			w.Header().Set("Muh-Checkpoint", old)
			w.Header().Set("Muh-Checkout", status)
			w.Header().Set("Muh-Progress", fmt.Sprint(s.progress))
			if p != nil {
				w.Header().Set("Muh-Window", "1")
			}
			s.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			if err := http.NewResponseController(w).Flush(); err == nil {
				s.reportedCheckout(id, w.Header())
			}
			return
		}
		changed := s.listenLocked()
		s.mu.Unlock()
		select {
		case <-q.Context().Done():
			return
		case <-timer:
			wait = false
		case <-changed:
		}
	}
}

func (s *peerWakeState) transferContext(fallback context.Context) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.window != nil && !s.window.manual {
		return s.window.ctx
	}
	return fallback
}
func (s *peerWakeState) manualSync() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.window != nil {
		s.window.manual = true
	}
}
func (s *peerWakeState) scheduled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.window != nil
}

func (s *peerWakeState) canFetch(w *peerWindow, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return w.manual || (w.peers[id] != nil && w.peers[id].online)
}

func (s *peerWakeState) disconnected(w *peerWindow, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := w.peers[id]; p != nil {
		p.online = false
	}
}

// A successful ping can be followed by a failed Git connection. Put that
// peer back into discovery; Git conflicts and content errors are terminal.
func (r *Repo) retryWindowConnection(ctx context.Context, p Peer, err error) bool {
	w, _ := ctx.Value(windowContextKey{}).(*peerWindow)
	var netErr *net.OpError
	var timeout net.Error
	if ctx.Err() != nil || w == nil || (!errors.As(err, &netErr) && !interrupted(err) && !(errors.As(err, &timeout) && timeout.Timeout())) {
		return false
	}
	s := &r.peerWake
	s.mu.Lock()
	peer := w.peers[p.ID]
	retry := s.window == w && w.discovering && peer != nil && !peer.exchanged
	if retry {
		peer.online, peer.initiate, peer.attempted = false, false, false
		s.notifyLocked()
	}
	s.mu.Unlock()
	if retry {
		r.event("detail", fmt.Sprintf("Scheduled sync will retry %s · %v", p.Label(), err))
	}
	return retry
}

// Only an authenticated response or an incoming Git exchange makes a peer
// eligible as a blob source. Leave completed and terminal attempts alone.
func (r *Repo) probeWindow(w *peerWindow, until time.Time) {
	ctx, cancel := context.WithDeadline(w.ctx, until)
	defer cancel()
	var probes sync.WaitGroup
	slots := make(chan struct{}, 8)
	s := &r.peerWake
	s.mu.Lock()
	var pending []*windowPeer
	for _, p := range w.peers {
		if !p.attempted && !p.exchanged && p.incoming == 0 {
			pending = append(pending, p)
		}
	}
	s.mu.Unlock()
	for _, p := range pending {
		probes.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			probe, stop := context.WithTimeout(ctx, probeTimeout)
			defer stop()
			head, _ := r.Heads()
			_, header, err := r.exchange(probe, p.Peer, "GET", "/v3/tip?discover", head, nil, 0)
			if err != nil {
				r.event("detail", "Scheduled ping · "+p.Label()+" · "+err.Error())
				return
			}
			s.mu.Lock()
			p.online = true
			if header.Get("Muh-Initiator") != p.ID {
				p.initiate = true
			}
			s.notifyLocked()
			s.mu.Unlock()
		})
	}
	probes.Wait()
}

func (r *Repo) syncWindowGroup(w *peerWindow, group []Peer) error {
	if !r.session.TryLock() {
		return errors.New("sync is already active")
	}
	defer r.session.Unlock()
	matched, err := r.sync(w.ctx, group, true)
	s := &r.peerWake
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, head := range matched {
		p := w.peers[id]
		r.matchLocked(p, head)
		p.agreed = true
	}
	return err
}

func (r *Repo) discoverWindow(w *peerWindow, until time.Time) error {
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	// Give an elected lower-ID initiator the first metadata exchange.
	// Ordering connected devices prevents independent merge commits when
	// three or more windows overlap. A lost initiator cannot block the rest.
	var turn <-chan time.Time
	yielded := false
	var errs []error
	var lastListener *peerService
	var retry <-chan time.Time
	probeDue := true
	expired := false
	for w.ctx.Err() == nil {
		expired = expired || !time.Now().Before(until)
		s := &r.peerWake
		s.mu.Lock()
		var group []Peer
		missing, incoming := false, false
		waitLower := false
		for _, p := range w.peers {
			if p.ID < r.ID && p.scheduled && p.online && !p.agreed && p.waitErr == nil {
				waitLower = true
				break
			}
		}
		for _, p := range w.peers {
			if p.incoming != 0 {
				incoming = true
			}
			if !p.attempted && !p.exchanged {
				missing = true
				if p.online && p.initiate && p.incoming == 0 {
					if waitLower && !yielded && !expired {
						if turn == nil {
							turn = time.After(probeTimeout)
						}
					} else {
						p.attempted = true
						group = append(group, p.Peer)
					}
				}
			}
		}
		finished := len(group) == 0 && !incoming && (expired || !missing)
		if finished {
			w.discovering = false
		}
		changed := s.listenLocked()
		listener := r.service.Load()
		if r.device != nil {
			listener = r.device.host.service.Load()
		}
		s.mu.Unlock()
		if len(group) > 0 {
			if err := r.syncWindowGroup(w, group); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if finished {
			break
		}
		if !expired && missing && (probeDue || (listener != nil && listener.invite != "" && listener != lastListener)) {
			lastListener, probeDue = listener, false
			r.probeWindow(w, until)
			retry = time.After(probeInterval)
			continue
		}
		select {
		case <-w.ctx.Done():
		case <-changed:
		case <-turn:
			yielded = true
		case <-retry:
			probeDue = true
		case <-timer.C:
			expired = true
		}
	}
	return errors.Join(errs...)
}

// A remote wait starts at the metadata acknowledgement, even when discovery
// is still open for another device. Recheck local and remote state together:
// a late publication can replace the checkout while an earlier wait drains.
func (r *Repo) finishWindow(w *peerWindow) error {
	s := &r.peerWake
	timer := time.NewTimer(stalledCheckout)
	defer timer.Stop()
	var progress uint64
	for {
		s.mu.Lock()
		head, _, status := r.checkoutStatusLocked()
		var errs []error
		matched, busy := false, false
		for _, p := range w.peers {
			matched = matched || p.exchanged
			busy = busy || p.incoming != 0 || p.exchanged && !p.settled
			if p.waitErr != nil {
				errs = append(errs, p.waitErr)
			}
		}
		if status == "failed" {
			errs = append(errs, s.failure)
		}
		if progress != s.progress {
			progress = s.progress
			timer.Reset(stalledCheckout)
		}
		var receipts []Peer
		if !busy && status == "ready" {
			for _, p := range w.peers {
				if p.scheduled && p.exchanged && (!p.reported || p.reportedHead != head) {
					p.reported, p.reportedHead = true, head
					receipts = append(receipts, p.Peer)
				}
			}
		}
		changed := s.listenLocked()
		s.mu.Unlock()
		if len(receipts) != 0 {
			// A cold partner may just be opening its wait connection. Deliver
			// our final checkpoint before withdrawing our listener.
			var sent sync.WaitGroup
			for _, p := range receipts {
				sent.Go(func() {
					ctx, cancel := context.WithTimeout(w.ctx, probeTimeout)
					defer cancel()
					r.exchange(ctx, p, "GET", "/v3/tip", head, nil, 0)
				})
			}
			sent.Wait()
			continue
		}
		if !busy && (!matched || status == "ready" || status == "failed") {
			return errors.Join(errs...)
		}
		select {
		case <-changed:
		case <-w.ctx.Done():
			return w.ctx.Err()
		case <-timer.C:
			s.mu.Lock()
			advanced := s.progress != progress
			s.mu.Unlock()
			if !advanced && status == "pending" {
				return errors.New("local checkout stopped making progress")
			}
			timer.Reset(stalledCheckout)
		}
	}
}

func (r *Repo) legacyDrain(ctx context.Context, p *windowPeer) error {
	// Older peers only acknowledge durable metadata. Keep serving their
	// verified block requests until one quiet interval after the last send.
	start := time.Now()
	r.peerWake.mu.Lock()
	p.legacy = true
	r.peerWake.mu.Unlock()
	for {
		s := &r.peerWake
		s.mu.Lock()
		last, sending := p.lastBlock, p.sending
		changed := s.listenLocked()
		s.mu.Unlock()
		if last.Before(start) {
			last = start
		}
		left := time.Until(last.Add(legacyBlobGrace))
		if left <= 0 && sending == 0 {
			return nil
		}
		var timer <-chan time.Time
		if left > 0 {
			timer = time.After(left)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer:
		case <-changed:
		}
	}
}

func (r *Repo) waitPeerCheckout(ctx context.Context, p *windowPeer, target string) error {
	s := &r.peerWake
	var previous string
	lastChange := time.Now()
	for ctx.Err() == nil {
		s.mu.Lock()
		ready := p.verified && p.checkpoint == target
		s.mu.Unlock()
		if ready {
			return nil
		}
		_, header, err := r.exchange(ctx, p.Peer, "GET", "/v3/tip?wait", target, nil, 0)
		s.mu.Lock()
		ready = p.verified && p.checkpoint == target
		s.mu.Unlock()
		if ready {
			return nil
		}
		if err != nil {
			return fmt.Errorf("wait for %s: %w", p.Label(), err)
		}
		switch header.Get("Muh-Checkout") {
		case "":
			return r.legacyDrain(ctx, p)
		case "failed":
			return fmt.Errorf("checkout on %s needs attention", p.Label())
		case "working":
			if header.Get("Muh-Head") == target {
				lastChange = time.Now()
			}
		}
		progress := target + "/" + header.Get("Muh-Head") + "/" + header.Get("Muh-Progress")
		if previous != progress {
			lastChange, previous = time.Now(), progress
		} else if time.Since(lastChange) >= stalledCheckout {
			return fmt.Errorf("checkout on %s stopped making progress", p.Label())
		}
	}
	return ctx.Err()
}

// ScheduledWindow exchanges committed Git history with available paired
// devices. The deadline ends discovery. Already negotiated checkouts on either
// device can continue until verified, failed, or stopped by the Android job.
func (r *Repo) ScheduledWindow(ctx context.Context, until time.Time) (err error) {
	if r.network == nil {
		return errors.New("scheduled sync requires a peer listener")
	}
	s := &r.peerWake
	s.mu.Lock()
	w := s.window
	if w == nil {
		w = r.newWindowLocked()
	}
	if w.active {
		s.mu.Unlock()
		return errors.New("scheduled window is already active")
	}
	reached := make(map[string]bool)
	for {
		w.active = true
		s.mu.Unlock()
		changed, runErr := r.runWindowOnWiFi(ctx, w, until)
		s.mu.Lock()
		retry := changed && ctx.Err() == nil && r.ctx.Err() == nil && time.Now().Before(until)
		for id, p := range w.peers {
			if p.exchanged && (!retry || p.settled && p.waitErr == nil) {
				reached[id] = true
			}
		}
		w.cancel()
		if retry {
			// Requests and transfers on the old network were cancelled. Start
			// fresh discovery inside the same UTC window and keep the peer IDs.
			w = r.newWindowLocked()
			s.notifyLocked()
			continue
		}
		s.window = nil
		s.notifyLocked()
		s.mu.Unlock()
		err = runErr
		break
	}
	switch {
	case err != nil:
		r.event("waiting", fmt.Sprintf("Scheduled sync · %d/%d peers · %v", len(reached), len(w.peers), err))
	case len(reached) == 0:
		message := "Scheduled sync · no peers reached"
		if invite, why := r.Invitation(); invite == "" && why != "" {
			message += " · " + why
		}
		r.event("warning", message)
	default:
		r.event("result", fmt.Sprintf("Scheduled sync · exchanged with %d/%d peers", len(reached), len(w.peers)))
	}
	return err
}

// Wait on Android's network callback while there is no permitted Wi-Fi.
// A route change cancels all work on that generation, including blob waits.
func (r *Repo) runWindowOnWiFi(ctx context.Context, w *peerWindow, until time.Time) (changed bool, err error) {
	if ctx.Err() != nil || len(w.peers) == 0 {
		return false, ctx.Err()
	}
	stopJob := context.AfterFunc(ctx, w.cancel)
	defer stopJob()
	deadline := time.NewTimer(time.Until(until))
	defer deadline.Stop()
	for {
		route, live := r.network.current()
		if w.ctx.Err() != nil {
			return false, w.ctx.Err()
		}
		if route.handle != 0 {
			stopRoute := context.AfterFunc(live, w.cancel)
			defer stopRoute()
			err := r.discoverWindow(w, until)
			if w.ctx.Err() == nil {
				err = errors.Join(err, r.finishWindow(w))
			}
			return live.Err() != nil, errors.Join(err, w.ctx.Err())
		}
		select {
		case <-w.ctx.Done():
			return false, w.ctx.Err()
		case <-deadline.C:
			return false, nil
		case <-live.Done():
		}
	}
}
