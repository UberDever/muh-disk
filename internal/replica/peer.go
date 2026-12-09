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
	"github.com/UberDever/muh-disk/internal/gitdb"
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
	// Link the completed private file once. Simultaneous creators use the
	// winner. saveCfg syncs this directory before the listener can start.
	err = atomicPublish(path, b, os.Link)
	if os.IsExist(err) {
		return os.ReadFile(path)
	}
	return b, err
}
func (r *Repo) serve(ctx context.Context, ln net.Listener) {
	defer ln.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v3/tip", func(w http.ResponseWriter, q *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /v3/head", func(w http.ResponseWriter, q *http.Request) {
		r.activity.RLock()
		defer r.activity.RUnlock()
		id, _ := r.Heads()
		var pack []byte
		var e error
		if id != "" && id != q.Header.Get("Muh-Head") {
			r.mu.Lock()
			id, pack, e = r.db.Pack()
			r.mu.Unlock()
		}
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		if id != "" && id == q.Header.Get("Muh-Head") {
			r.requestPlan()
		}
		w.Header().Set("Muh-Head", id)
		r.event("info", fmt.Sprintf("Serving Git HEAD %.8s", id))
		if _, err := w.Write(pack); err != nil {
			r.event("waiting", "Git send interrupted: "+err.Error())
		}
	})
	mux.HandleFunc("POST /v3/head", func(w http.ResponseWriter, q *http.Request) {
		r.activity.RLock()
		defer r.activity.RUnlock()
		id := q.Header.Get("Muh-Head")
		pack, e := readLimit(q.Body, 128<<20)
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if e = r.importChecked(id, pack); e == nil {
			e = r.db.Merge(id, r.cfg.Device, 0, true)
		}
		if e != nil {
			r.event("error", e.Error())
			http.Error(w, e.Error(), 409)
			return
		}
		r.registryHead.Store(&id)
		r.revision.Add(1)
		w.WriteHeader(http.StatusNoContent)
		// HEAD is durable. Release the sender before local blob work starts.
		if err := http.NewResponseController(w).Flush(); err != nil {
			r.event("waiting", "Git acknowledgement interrupted: "+err.Error())
		}
		r.event("done", fmt.Sprintf("Accepted peer HEAD %.8s", id))
		if err := r.planLocked(); err != nil {
			r.event("error", "Plan blob transfers: "+err.Error())
		}
	})
	mux.HandleFunc("GET /ipfs/{cid}", func(w http.ResponseWriter, q *http.Request) {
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
			r.event("waiting", "Interrupted IPFS send: "+err.Error())
		} else {
			r.event("detail", fmt.Sprintf("Sent IPFS block %s · %d bytes", id, sent))
		}
	})
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 3 * time.Minute, WriteTimeout: 3 * time.Minute, IdleTimeout: 30 * time.Second, Handler: mux}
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
	cfg := &tls.Config{Certificates: []tls.Certificate{r.cert}, MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, VerifyConnection: func(s tls.ConnectionState) error {
		if len(s.PeerCertificates) != 1 || digest(s.PeerCertificates[0].Raw) != p.ID {
			return errors.New("peer fingerprint mismatch")
		}
		return nil
	}}
	route, live := r.network.current()
	if route.handle == 0 {
		return nil, "", errors.New(route.problem)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	expire := context.AfterFunc(live, func() {
		cancel(errors.New("Wi-Fi changed during sync. Check the peer’s current invitation and retry on the same Wi-Fi"))
	})
	defer expire()
	tr := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true, DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
		// This transport serves just this request. Bind even a pending DNS lookup to its lifetime.
		return r.network.dial(ctx, route, addr)
	}}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base := url.URL{Scheme: "https", Host: p.Address}
	q, e := http.NewRequestWithContext(ctx, method, base.String()+endpoint, bytes.NewReader(body))
	if e != nil {
		return nil, "", e
	}
	q.Header.Set("Muh-Head", id)
	resp, e := client.Do(q)
	if e != nil {
		return nil, "", e
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := readLimit(resp.Body, 1024)
		return nil, "", &peerResponseError{resp.StatusCode, fmt.Sprintf("%s: %s %s", p.Address, resp.Status, strings.TrimSpace(string(b)))}
	}
	b, e := readLimit(resp.Body, max)
	return b, resp.Header.Get("Muh-Head"), e
}
func (r *Repo) importChecked(id string, pack []byte) error {
	if e := r.db.Import(id, pack); e != nil {
		return e
	}
	files, e := r.db.Entries(id)
	if e != nil {
		return e
	}
	for p, b := range files {
		if !safePath(p) {
			return errors.New("invalid peer path")
		}
		n, blob, err := parseNode(p, b)
		if err != nil {
			return err
		}
		typ, wantBlob := FileType(p)
		if blob != wantBlob || blob && typ != n.MIME {
			return fmt.Errorf("%s does not match the repository MIME rules", p)
		}
	}
	return nil
}
func (r *Repo) CommitSync(peers []Peer) error {
	if !r.session.TryLock() {
		return errors.New("sync is already active")
	}
	defer r.session.Unlock()
	if e := r.remember(peers); e != nil {
		return e
	}
	if e := r.commit(); e != nil {
		return e
	}
	return r.sync(peers)
}
func (r *Repo) Sync(peers []Peer) error {
	if !r.session.TryLock() {
		return errors.New("sync is already active")
	}
	defer r.session.Unlock()
	if e := r.remember(peers); e != nil {
		return e
	}
	return r.sync(peers)
}
func interrupted(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func (r *Repo) fetchHead(p Peer, current string) ([]byte, string, error) {
	pack, id, err := r.request(r.ctx, p, "GET", "/v3/head", current, nil, 128<<20)
	if interrupted(err) && r.ctx.Err() == nil {
		r.event("waiting", "Fetch interrupted · retrying "+p.Name)
		return r.request(r.ctx, p, "GET", "/v3/head", current, nil, 128<<20)
	}
	return pack, id, err
}

func (r *Repo) publishHead(p Peer, id string, pack []byte) error {
	for attempt := 0; attempt < 2; attempt++ {
		_, _, err := r.request(r.ctx, p, "POST", "/v3/head", id, pack, 1024)
		if !interrupted(err) || r.ctx.Err() != nil {
			return err
		}
		r.event("waiting", "Publish interrupted · checking HEAD on "+p.Name)
		_, remote, checkErr := r.fetchHead(p, id)
		if checkErr != nil {
			return fmt.Errorf("confirm HEAD on %s: %w", p.Name, checkErr)
		}
		if remote == id {
			return nil
		}
	}
	return fmt.Errorf("%s did not confirm HEAD %.8s", p.Name, id)
}

func (r *Repo) sync(peers []Peer) (err error) {
	r.event("info", fmt.Sprintf("Sync with %d selected peers", len(peers)))
	start := time.Now()
	defer func() {
		if err == nil {
			r.event("done", fmt.Sprintf("Git sync complete · %d peers · %s", len(peers), time.Since(start).Round(time.Millisecond)))
		}
	}()
	seen := map[string]string{}
	for _, p := range peers {
		r.event("info", "Fetching from "+p.Address)
		current, _ := r.Heads()
		pack, id, e := r.fetchHead(p, current)
		if e != nil {
			return e
		}
		seen[p.ID] = id
		if id == "" {
			r.event("info", p.Name+" has no commits")
			continue
		}
		if id == current {
			r.event("done", fmt.Sprintf("%s up to date · %.8s", p.Name, id))
			continue
		}
		r.event("info", fmt.Sprintf("Fetched %.8s from %s · %d metadata bytes", id, p.Name, len(pack)))
		r.mu.Lock()
		e = r.importChecked(id, pack)
		if e == nil {
			e = r.db.Merge(id, r.cfg.Device, 0, false)
		}
		var conflicts *gitdb.ConflictPaths
		if errors.As(e, &conflicts) {
			r.conflicts.Store(conflicts)
			r.conflict = id
		}
		if e == nil {
			var merged string
			merged, e = r.db.Ref("HEAD")
			if e == nil {
				r.registryHead.Store(&merged)
			}
		}
		r.mu.Unlock()
		if e != nil {
			return e
		}
	}
	// Every selected peer already reported this commit. No pack or Git scan is needed.
	current, _ := r.Heads()
	matches := true
	for _, p := range peers {
		if seen[p.ID] != current {
			matches = false
			break
		}
	}
	if matches {
		r.requestPlan()
		return nil
	}

	r.mu.Lock()
	id, e := r.db.Ref("HEAD")
	var pack []byte
	if e == nil {
		e = r.planLocked()
	}
	var publish []Peer
	for _, p := range peers {
		if seen[p.ID] != id {
			publish = append(publish, p)
		}
	}
	if e == nil && len(publish) > 0 && id != "" {
		id, pack, e = r.db.Pack()
	}
	r.mu.Unlock()
	if e != nil {
		return e
	}
	if id == "" {
		return nil
	}
	for _, p := range publish {
		r.event("info", fmt.Sprintf("Publishing %.8s to %s · %d metadata bytes", id, p.Name, len(pack)))
		if e = r.publishHead(p, id, pack); e != nil {
			return fmt.Errorf("local HEAD %.8s, publish to %s: %w", id, p.Name, e)
		}
		r.event("done", "Published to "+p.Address)
	}
	return nil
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
	if _, blob := FileType(p); blob {
		return "", "", errors.New("select a note")
	}
	a, e := r.db.Entries("HEAD")
	if e != nil {
		return "", "", e
	}
	b, e := r.db.Entries(r.conflict)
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
		_, blob := FileType(path)
		if blob || !slices.Contains(r.ConflictFiles(), path) {
			return errors.New("edit a conflicting note")
		}
		if _, ptr, e := parseNode(path, data); ptr || e != nil {
			return errors.New("invalid merged note")
		}
	}
	if e := r.db.MergeEdited(r.conflict, r.cfg.Device, side, false, edits); e != nil {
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
	r.event("done", "Resolved Git conflict")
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
		for _, known := range c.Peers {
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
