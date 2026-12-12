package replica

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

func (r *Repo) loadIdentity(registered bool) error {
	b := r.identityPEM
	if len(b) == 0 {
		p := filepath.Join(r.Root, "identity.pem")
		var err error
		b, err = os.ReadFile(p)
		if os.IsNotExist(err) && !registered {
			b, err = createIdentity(p)
		}
		if err != nil {
			return err
		}
	}
	cert, err := tls.X509KeyPair(b, b)
	if err != nil {
		return err
	}
	id := digest(cert.Certificate[0])
	if r.ID != "" && r.ID != id {
		return errors.New("certificate does not match the saved fingerprint")
	}
	r.identityPEM, r.cert, r.ID = b, cert, id
	return nil
}

func createIdentity(path string) ([]byte, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	template := x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(30, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, pub, priv)
	if err != nil {
		return nil, err
	}
	key, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	b := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
	// Publish only a complete key. A concurrent opener uses the winning key.
	// saveCfg syncs the private directory before the listener starts.
	err = atomicPublish(path, b, func(from, to string) error {
		dir, err := os.OpenRoot(filepath.Dir(to))
		if err != nil {
			return err
		}
		defer dir.Close()
		return renameExclusive(dir, filepath.Base(from), filepath.Base(to))
	})
	if errors.Is(err, os.ErrExist) {
		return os.ReadFile(path)
	}
	if err != nil {
		return nil, &os.PathError{Op: "save peer identity", Path: path, Err: err}
	}
	return b, nil
}
func (r *Repo) incomingPeer(q *http.Request) string {
	id := clientID(q)
	for _, p := range r.Config().Peers {
		if p.ID == id {
			return p.Label()
		}
	}
	return q.RemoteAddr
}

// Only Git exchange needs the new pointer decoder. Keep saved MIME
// fingerprints, invitations and block requests stable across upgrades.
func (m mimePolicy) wireSignature(endpoint string) string {
	sig := m.signature()
	if endpoint == "/v3/head" {
		return "overflow1-" + sig
	}
	return sig
}

func (r *Repo) repoHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v3/tip", r.serveTip)
	mux.HandleFunc("GET /v3/head", func(w http.ResponseWriter, q *http.Request) {
		finish := r.incomingGit(q)
		var served string
		var success bool
		defer func() { finish(served, success) }()
		r.activity.RLock()
		defer r.activity.RUnlock()
		id, _ := r.Heads()
		var pack []byte
		var e error
		if id != "" && id != q.Header.Get("Muh-Head") {
			r.mu.Lock()
			var bases []string
			if q.Header.Get("Muh-Incremental") == "1" {
				bases = append([]string{q.Header.Get("Muh-Head")}, strings.Fields(q.Header.Get("Muh-Bases"))...)
			}
			id, pack, e = r.db.PackSince("HEAD", bases)
			r.mu.Unlock()
		}
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		if id != "" && (id == q.Header.Get("Muh-Head") || r.peerWake.scheduled()) {
			r.requestPlan()
		}
		w.Header().Set("Muh-Head", id)
		r.writeCheckoutHeader(w.Header())
		if id != "" {
			r.event("info", fmt.Sprintf("Serving Git HEAD %.8s to %s", id, r.incomingPeer(q)))
		}
		_, err := w.Write(pack)
		if err == nil {
			err = http.NewResponseController(w).Flush()
		}
		if err != nil {
			r.event("waiting", "Git send interrupted · "+r.incomingPeer(q)+": "+err.Error())
		} else {
			served, success = id, true
			r.peerWake.reportedCheckout(clientID(q), w.Header())
		}
	})
	mux.HandleFunc("POST /v3/head", func(w http.ResponseWriter, q *http.Request) {
		finish := r.incomingGit(q)
		id := q.Header.Get("Muh-Head")
		var accepted bool
		defer func() { finish(id, accepted) }()
		r.activity.RLock()
		defer r.activity.RUnlock()
		pack, e := readLimit(q.Body, 128<<20)
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if e = r.importChecked(id, pack); e == nil {
			e = r.db.Merge(id, r.Config().Device, 0, true)
		}
		if e != nil {
			r.event("error", e.Error())
			http.Error(w, e.Error(), 409)
			return
		}
		previous, _ := r.Heads()
		if previous != id {
			r.event("result", fmt.Sprintf("Received HEAD %.8s from %s", id, r.incomingPeer(q)))
		}
		r.registryHead.Store(&id)
		r.revision.Add(1)
		accepted = true
		r.peerWake.notify()
		r.writeCheckoutHeader(w.Header())
		w.WriteHeader(http.StatusNoContent)
		// HEAD is durable. Release the sender before local blob work starts.
		if err := http.NewResponseController(w).Flush(); err != nil {
			r.event("waiting", "Git acknowledgement interrupted · "+r.incomingPeer(q)+": "+err.Error())
		} else {
			r.peerWake.reportedCheckout(clientID(q), w.Header())
		}
		r.event("done", fmt.Sprintf("Accepted peer HEAD %.8s", id))
		if err := r.planPendingLocked(); err != nil {
			r.peerWake.fail(id, err)
			r.event("error", "Plan blob transfers: "+err.Error())
		}
	})
	mux.HandleFunc("GET /ipfs/{cid}", func(w http.ResponseWriter, q *http.Request) {
		defer r.servingBlock(q)()
		r.activity.RLock()
		defer r.activity.RUnlock()
		id := q.PathValue("cid")
		if !validID(id) {
			http.NotFound(w, q)
			return
		}
		raw, e := r.localBlock(id, manifestLimit)
		if e != nil {
			http.NotFound(w, q)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.ipld.raw")
		sent, err := w.Write(raw)
		if err != nil {
			r.event("waiting", "Interrupted IPFS send · "+r.incomingPeer(q)+": "+err.Error())
		} else {
			r.event("detail", fmt.Sprintf("Sent IPFS block %s · %d bytes", id, sent))
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		// A peer can be unpaired while a TLS connection is idle.
		id := clientID(q)
		if !slices.ContainsFunc(r.Config().Peers, func(p Peer) bool { return p.ID == id }) {
			http.Error(w, "unpaired peer", http.StatusForbidden)
			return
		}
		sig := r.wireSignature(q.URL.Path)
		w.Header().Set("Muh-MIME", sig)
		if q.Header.Get("Muh-MIME") != sig {
			http.Error(w, "repository MIME rules differ or peer needs an update", http.StatusConflict)
			return
		}
		mux.ServeHTTP(w, q)
	})
}
func (r *Repo) serve(ctx context.Context, ln net.Listener) {
	defer ln.Close()
	var handler http.Handler
	if r.hub != nil {
		handler = r.hub
	} else {
		handler = r.repoHandler()
	}
	srv := &http.Server{BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 3 * time.Minute, WriteTimeout: 3 * time.Minute, IdleTimeout: 30 * time.Second, Handler: handler}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{r.cert}, ClientAuth: tls.RequireAnyClientCert, VerifyConnection: func(s tls.ConnectionState) error {
		if len(s.PeerCertificates) != 1 {
			return errors.New("peer certificate required")
		}
		id := digest(s.PeerCertificates[0].Raw)
		for _, p := range r.Config().Peers {
			if p.ID == id {
				return nil
			}
		}
		return errors.New("unpaired peer")
	}}
	done := context.AfterFunc(ctx, func() { srv.Close() })
	defer done()
	if e := srv.Serve(tls.NewListener(ln, cfg)); e != nil && !errors.Is(e, http.ErrServerClosed) && ctx.Err() == nil {
		r.event("error", e.Error())
	}
}

type peerResponseError struct {
	code    int
	message string
}

func (e *peerResponseError) Error() string { return e.message }

func (r *Repo) request(ctx context.Context, p Peer, method, endpoint, id string, body []byte, max int64) ([]byte, string, error) {
	b, header, err := r.exchange(ctx, p, method, endpoint, id, body, max)
	return b, header.Get("Muh-Head"), err
}

// Only a single sequential blob stream owns this pool. A route change
// invalidates every connection, including a dial still in flight.
type blockPoolKey struct{}
type blockTransport struct {
	live context.Context
	tr   *http.Transport
}
type blockPool map[Peer]blockTransport

func (pool blockPool) close() {
	for _, c := range pool {
		c.tr.CloseIdleConnections()
	}
}
func (r *Repo) exchange(ctx context.Context, p Peer, method, endpoint, id string, body []byte, max int64) ([]byte, http.Header, error) {
	var repository string
	if r.device != nil {
		c := r.Config()
		if !slices.Contains(c.Peers, p) {
			return nil, nil, errors.New("device access changed")
		}
		repository = c.RepositoryID
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{r.cert}, MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, VerifyConnection: func(s tls.ConnectionState) error {
		if len(s.PeerCertificates) != 1 || digest(s.PeerCertificates[0].Raw) != p.ID {
			return errors.New("peer fingerprint mismatch")
		}
		return nil
	}}
	route, live := r.network.current()
	if route.handle == 0 {
		return nil, nil, errors.New(route.problem)
	}
	stream := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	expire := context.AfterFunc(live, func() {
		cancel(errors.New("Wi-Fi changed during sync. Check the peer’s current invitation and retry on the same Wi-Fi"))
	})
	defer expire()
	pool, _ := ctx.Value(blockPoolKey{}).(blockPool)
	cached := pool[p]
	tr := cached.tr
	if tr == nil || live != cached.live {
		if tr != nil {
			tr.CloseIdleConnections()
		}
		tr = &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: pool == nil, IdleConnTimeout: 15 * time.Second, MaxIdleConnsPerHost: 1,
			DialContext: func(dialCtx context.Context, _, addr string) (net.Conn, error) {
				// net/http detaches dials from request cancellation.
				dial, stop := context.WithCancel(dialCtx)
				defer stop()
				cancelRoute := context.AfterFunc(live, stop)
				defer cancelRoute()
				cancelStream := context.AfterFunc(stream, stop)
				defer cancelStream()
				return r.network.dial(dial, route, addr)
			}}
		if pool == nil {
			defer tr.CloseIdleConnections()
		} else {
			pool[p] = blockTransport{live, tr}
		}
	}
	client := http.Client{Transport: tr, Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base := url.URL{Scheme: "https", Host: p.Address}
	q, e := http.NewRequestWithContext(ctx, method, base.String()+endpoint, bytes.NewReader(body))
	if e != nil {
		return nil, nil, e
	}
	if repository != "" {
		q.Header.Set(repoHeader, repository)
	}
	q.Header.Set("Muh-Head", id)
	if method == "GET" && endpoint == "/v3/head" && id != "" {
		q.Header.Set("Muh-Incremental", "1")
		bases, err := r.db.RecentBases(id)
		if err != nil {
			return nil, nil, err
		}
		q.Header.Set("Muh-Bases", strings.Join(bases, " "))
	}
	q.Header.Set("Muh-MIME", r.wireSignature(q.URL.Path))
	metadata := strings.HasPrefix(endpoint, "/v3/")
	if metadata {
		r.writeCheckoutHeader(q.Header)
	}
	resp, e := client.Do(q)
	if e != nil {
		if p.Name != "" && p.Name != p.Address {
			return nil, nil, fmt.Errorf("%s: %w", p.Name, e)
		}
		return nil, nil, e
	}
	defer resp.Body.Close()
	if q.URL.Path == "/v3/head" && resp.StatusCode == http.StatusConflict && resp.Header.Get("Muh-MIME") == r.signature() {
		return nil, nil, errors.New("update the peer to muh disk 0.3.32 or later")
	}
	if resp.StatusCode/100 != 2 {
		b, _ := readLimit(resp.Body, 1024)
		return nil, nil, &peerResponseError{resp.StatusCode, fmt.Sprintf("%s: %s %s", p.Label(), resp.Status, strings.TrimSpace(string(b)))}
	}
	if repository != "" && resp.Header.Get(repoHeader) != repository {
		return nil, nil, errors.New("repository ID mismatch; both devices need muh disk 0.4")
	}
	if resp.Header.Get("Muh-MIME") != r.wireSignature(q.URL.Path) {
		return nil, nil, errors.New("repository MIME rules differ")
	}
	b, e := readLimit(resp.Body, max)
	if metadata && e == nil {
		r.peerWake.reportedCheckout(p.ID, q.Header)
		r.peerWake.observeCheckout(p.ID, resp.Header)
	}
	return b, resp.Header, e
}
func (r *Repo) importChecked(id string, pack []byte) error {
	if e := r.db.Import(id, pack); e != nil {
		return e
	}
	// Full mode and path validation still applies. Read bodies only when
	// their identity differs from the already accepted entry at that path.
	trusted := map[string]gitdb.ObjectID{}
	if err := r.db.Walk("HEAD", nil, func(p string, oid gitdb.ObjectID, _ func() ([]byte, error)) error {
		trusted[p] = oid
		return nil
	}); err != nil {
		return err
	}
	return r.db.Walk(id, nil, func(p string, oid gitdb.ObjectID, read func() ([]byte, error)) error {
		if !safePath(p) {
			return errors.New("invalid peer path")
		}
		if old, ok := trusted[p]; ok && old == oid {
			return nil
		}
		b, e := read()
		if e != nil {
			return e
		}
		if _, _, err := r.parseNode(p, b); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		return nil
	})
}
func (r *Repo) CommitSync(peers []Peer) error {
	if !r.session.TryLock() {
		return errors.New("sync is already active")
	}
	defer r.session.Unlock()
	r.peerWake.manualSync()
	if e := r.remember(peers); e != nil {
		return e
	}
	if e := r.commit(); e != nil {
		return e
	}
	// Commit already scheduled local checkout.
	if len(peers) == 0 {
		return nil
	}
	_, err := r.sync(r.ctx, peers, false)
	return err
}
func (r *Repo) Sync(peers []Peer) error { return r.SyncContext(r.ctx, peers) }

func (r *Repo) SyncContext(ctx context.Context, peers []Peer) error {
	if !r.session.TryLock() {
		return errors.New("sync is already active")
	}
	defer r.session.Unlock()
	r.peerWake.manualSync()
	if e := r.remember(peers); e != nil {
		return e
	}
	_, err := r.sync(ctx, peers, false)
	if err == nil && len(peers) == 0 {
		r.event("result", "No peers selected for sync")
	}
	return err
}
func interrupted(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func (r *Repo) fetchHead(ctx context.Context, p Peer, current string) ([]byte, string, error) {
	pack, id, err := r.request(ctx, p, "GET", "/v3/head", current, nil, 128<<20)
	if interrupted(err) && ctx.Err() == nil {
		r.event("waiting", "Fetch interrupted · retrying "+p.Label())
		return r.request(ctx, p, "GET", "/v3/head", current, nil, 128<<20)
	}
	return pack, id, err
}

func (r *Repo) publishHead(ctx context.Context, p Peer, id string, pack []byte) error {
	for attempt := 0; attempt < 2; attempt++ {
		_, _, err := r.request(ctx, p, "POST", "/v3/head", id, pack, 1024)
		if !interrupted(err) || ctx.Err() != nil {
			return err
		}
		r.event("waiting", "Publish interrupted · checking HEAD on "+p.Label())
		_, remote, checkErr := r.fetchHead(ctx, p, id)
		if checkErr != nil {
			return fmt.Errorf("confirm HEAD on %s: %w", p.Label(), checkErr)
		}
		if remote == id {
			return nil
		}
	}
	return fmt.Errorf("%s did not confirm HEAD %.8s", p.Label(), id)
}

func (r *Repo) pullHead(ctx context.Context, p Peer) (string, error) {
	r.event("info", "Fetching from "+p.Label())
	current, _ := r.Heads()
	pack, id, err := r.fetchHead(ctx, p, current)
	if err != nil {
		return "", err
	}
	if id == "" {
		r.event("info", p.Label()+" has no commits")
		return id, nil
	}
	if id == current {
		r.event("done", fmt.Sprintf("%s up to date · %.8s", p.Label(), id))
		return id, nil
	}
	r.event("info", fmt.Sprintf("Fetched %.8s from %s · %d metadata bytes", id, p.Label(), len(pack)))
	r.mu.Lock()
	defer r.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if err = r.importChecked(id, pack); err == nil {
		err = r.db.Merge(id, r.Config().Device, 0, false)
	}
	var conflicts *gitdb.ConflictPaths
	if errors.As(err, &conflicts) {
		r.conflicts.Store(conflicts)
		r.conflict = id
		r.peerWake.notify()
	}
	if err == nil {
		var merged string
		merged, err = r.db.Ref("HEAD")
		if err == nil {
			if merged != current {
				r.event("result", fmt.Sprintf("Received HEAD %.8s from %s", id, p.Label()))
			}
			r.registryHead.Store(&merged)
			r.peerWake.notify()
		}
	}
	return id, err
}

// Fetch and merge before publishing the common HEAD to the group. A manual
// session stops on its first error. A wake also serves the remaining peers.
func (r *Repo) sync(ctx context.Context, peers []Peer, bestEffort bool) (matched map[string]string, err error) {
	r.event("info", fmt.Sprintf("Sync with %d selected peers", len(peers)))
	start := time.Now()
	defer func() {
		if err == nil && len(matched) > 0 {
			level := "result"
			if bestEffort {
				level = "detail" // The scheduled window reports its final outcome.
			}
			r.event(level, fmt.Sprintf("Git sync complete · %d peers · %s", len(matched), time.Since(start).Round(time.Millisecond)))
		}
	}()
	matched = make(map[string]string)
	seen := make(map[string]string)
	var problems []error
	for _, p := range peers {
		id, e := r.pullHead(ctx, p)
		if e != nil {
			if !bestEffort || ctx.Err() != nil {
				return matched, e
			}
			if !r.retryWindowConnection(ctx, p, e) {
				problems = append(problems, fmt.Errorf("fetch from %s: %w", p.Label(), e))
			}
			continue
		}
		seen[p.ID] = id
	}
	// Every selected peer already reported this commit. No pack or Git scan is needed.
	current, _ := r.Heads()
	for peerID, head := range seen {
		if head == current {
			matched[peerID] = head
		}
	}
	if len(matched) == len(seen) {
		r.requestPlan()
		return matched, errors.Join(problems...)
	}

	r.mu.Lock()
	id, e := r.db.Ref("HEAD")
	var pack []byte
	if e == nil {
		if bestEffort {
			e = r.planPendingLocked()
		} else {
			e = r.planLocked()
		}
	}
	var publish []Peer
	for _, p := range peers {
		if remote, ok := seen[p.ID]; ok && remote == id {
			matched[p.ID] = id
		} else if ok {
			delete(matched, p.ID)
			publish = append(publish, p)
		}
	}
	r.mu.Unlock()
	if e != nil {
		return matched, errors.Join(append(problems, e)...)
	}
	if id == "" {
		return matched, errors.Join(problems...)
	}
	// Group identical histories and keep at most one outbound pack.
	slices.SortStableFunc(publish, func(a, b Peer) int { return strings.Compare(seen[a.ID], seen[b.ID]) })
	var previous string
	for i, p := range publish {
		if i == 0 || previous != seen[p.ID] {
			previous = seen[p.ID]
			_, pack, e = r.db.PackSince(id, []string{previous})
			if e != nil {
				return matched, errors.Join(append(problems, e)...)
			}
		}
		r.event("info", fmt.Sprintf("Serving Git HEAD %.8s to %s · %d metadata bytes", id, p.Label(), len(pack)))
		if e = r.publishHead(ctx, p, id, pack); e != nil {
			e = fmt.Errorf("local HEAD %.8s, publish to %s: %w", id, p.Label(), e)
			if !bestEffort || ctx.Err() != nil {
				return matched, e
			}
			if !r.retryWindowConnection(ctx, p, e) {
				problems = append(problems, e)
			}
			continue
		}
		matched[p.ID] = id
		r.event("done", "Published to "+p.Label())
	}
	return matched, errors.Join(problems...)
}
func (r *Repo) Conflict() bool { return r.conflicts.Load() != nil }
func (r *Repo) ConflictFiles() []string {
	if c := r.conflicts.Load(); c != nil {
		return slices.Clone(c.Paths)
	}
	return nil
}
func (r *Repo) NoteVersions(p string) (string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.ConflictFiles(), p) {
		return "", "", errors.New("select a conflicting path")
	}
	if _, blob := r.FileType(p); blob {
		return "", "", errors.New("select a note")
	}
	a, e := r.db.SelectedEntries([]string{p})
	if e != nil {
		return "", "", e
	}
	b, e := r.db.SelectedAt(r.conflict, []string{p})
	if e == nil && (!utf8.Valid(a[p]) || !utf8.Valid(b[p]) || bytes.IndexByte(a[p], 0) >= 0 || bytes.IndexByte(b[p], 0) >= 0) {
		return "", "", errors.New("binary conflict: choose a replica version")
	}
	return string(a[p]), string(b[p]), e
}
func (r *Repo) Resolve(side int) error { return r.ResolveEdited(side, nil) }
func (r *Repo) ResolveEdited(side int, edits map[string][]byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conflict == "" || (side != 1 && side != 2) {
		return errors.New("no conflict to resolve")
	}
	for path, data := range edits {
		_, blob := r.FileType(path)
		if blob || !slices.Contains(r.ConflictFiles(), path) {
			return errors.New("edit a conflicting note")
		}
		if _, ptr, e := r.parseNode(path, data); ptr || e != nil {
			return errors.New("invalid merged note")
		}
	}
	if e := r.db.MergeEdited(r.conflict, r.Config().Device, side, false, edits); e != nil {
		return e
	}
	r.conflict = ""
	r.conflicts.Store(nil)
	head, err := r.db.Ref("HEAD")
	if err != nil {
		return err
	}
	r.registryHead.Store(&head)
	r.revision.Add(1)
	r.event("result", "Resolved Git conflict")
	return r.planLocked()
}

// Keep the owner’s peer selection for the next manual sync.
func (r *Repo) remember(group []Peer) error {
	cfg := r.Config()
	if slices.EqualFunc(cfg.Session, group, func(id string, p Peer) bool { return id == p.ID && slices.Contains(cfg.Peers, p) }) {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.cfg
	c.Session = nil
	for _, p := range group {
		paired := false
		for _, known := range r.Config().Peers {
			if p == known {
				paired = true
				break
			}
		}
		if !paired {
			return errors.New("peer selection changed; review the session")
		}
		c.Session = append(c.Session, p.ID)
	}
	return r.saveCfg(c)
}
