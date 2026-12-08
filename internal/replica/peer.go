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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func identity(root string) (tls.Certificate, string, error) {
	p := filepath.Join(root, "identity.pem")
	b, e := os.ReadFile(p)
	if os.IsNotExist(e) {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		template := x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(30, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature}
		der, err := x509.CreateCertificate(rand.Reader, &template, &template, pub, priv)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		key, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		b = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
		e = atomicWrite(p, b)
	}
	if e != nil {
		return tls.Certificate{}, "", e
	}
	c, e := tls.X509KeyPair(b, b)
	if e != nil {
		return c, "", e
	}
	return c, digest(c.Certificate[0]), nil
}
func (r *Repo) serve(ln net.Listener) {
	defer ln.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v3/tip", func(w http.ResponseWriter, q *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /v3/head", func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		id, e := r.db.Ref("HEAD")
		var pack []byte
		if e == nil && id != "" && id != q.Header.Get("Muh-Head") {
			id, pack, e = r.db.Pack()
		}
		r.mu.Unlock()
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		w.Header().Set("Muh-Head", id)
		r.event("info", fmt.Sprintf("Serving Git HEAD %.8s", id))
		w.Write(pack)
	})
	mux.HandleFunc("POST /v3/head", func(w http.ResponseWriter, q *http.Request) {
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
		if e == nil {
			r.revision.Add(1)
			e = r.planLocked()
		}
		if e != nil {
			r.event("error", e.Error())
			http.Error(w, e.Error(), 409)
			return
		}
		r.event("done", fmt.Sprintf("Accepted peer HEAD %.8s", id))
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /ipfs/{cid}", func(w http.ResponseWriter, q *http.Request) {
		id := q.PathValue("cid")
		if !validID(id) {
			http.NotFound(w, q)
			return
		}
		f, e := os.Open(filepath.Join(r.blocks, id))
		if e != nil {
			http.NotFound(w, q)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/vnd.ipld.raw")
		sent, err := io.Copy(w, f)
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
	done := context.AfterFunc(r.ctx, func() { srv.Close() })
	defer done()
	if e := srv.Serve(tls.NewListener(ln, cfg)); e != nil && !errors.Is(e, http.ErrServerClosed) && r.ctx.Err() == nil {
		r.event("error", e.Error())
	}
}
func (r *Repo) request(ctx context.Context, p Peer, method, endpoint, id string, body []byte, max int64) ([]byte, string, error) {
	cfg := &tls.Config{Certificates: []tls.Certificate{r.cert}, MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, VerifyConnection: func(s tls.ConnectionState) error {
		if len(s.PeerCertificates) != 1 || digest(s.PeerCertificates[0].Raw) != p.ID {
			return errors.New("peer fingerprint mismatch")
		}
		return nil
	}}
	tr := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	q, e := http.NewRequestWithContext(ctx, method, "https://"+p.Address+endpoint, bytes.NewReader(body))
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
		return nil, "", fmt.Errorf("%s: %s %s", p.Address, resp.Status, strings.TrimSpace(string(b)))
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
		n, blob, err := parseNode(b)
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
func (r *Repo) sync(peers []Peer) (err error) {
	r.event("info", fmt.Sprintf("Sync with %d selected peers", len(peers)))
	defer func() {
		if err != nil {
			r.event("error", err.Error())
		}
	}()
	seen := map[string]string{}
	for _, p := range peers {
		r.event("info", "Fetching from "+p.Address)
		current, _ := r.Heads()
		pack, id, e := r.request(r.ctx, p, "GET", "/v3/head", current, nil, 128<<20)
		if e != nil {
			return e
		}
		seen[p.ID] = id
		if id == "" || id == current {
			continue
		}
		r.mu.Lock()
		e = r.importChecked(id, pack)
		if e == nil {
			e = r.db.Merge(id, r.cfg.Device, 0, false)
		}
		var conflicts *gitdb.ConflictPaths
		if errors.As(e, &conflicts) {
			r.conflictPaths = conflicts.Paths
			r.conflict = id
		}
		r.mu.Unlock()
		if e != nil {
			return e
		}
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
		if _, _, e = r.request(r.ctx, p, "POST", "/v3/head", id, pack, 1024); e != nil {
			return e
		}
		r.event("done", "Published to "+p.Address)
	}
	return nil
}
func (r *Repo) Conflict() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.conflict != "" }
func (r *Repo) ConflictFiles() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.conflictPaths...)
}
func (r *Repo) NoteVersions(p string) (string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.conflictPaths, p) {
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
		if blob || !slices.Contains(r.conflictPaths, path) {
			return errors.New("edit a conflicting note")
		}
		if _, ptr, e := parseNode(data); ptr || e != nil {
			return errors.New("invalid merged note")
		}
	}
	if e := r.db.MergeEdited(r.conflict, r.cfg.Device, side, false, edits); e != nil {
		return e
	}
	r.conflict = ""
	r.conflictPaths = nil
	r.revision.Add(1)
	r.event("done", "Resolved Git conflict")
	return r.planLocked()
}

// Remember the most recent explicit selection. Reconnects use this group only.
func (r *Repo) remember(group []Peer) error {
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
func (r *Repo) watchConnections() {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	previous := ""
	online := false
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
		}
		c := r.Config()
		key := strings.Join(c.Session, ",")
		if key != previous {
			online = false
			previous = key
		}
		if len(c.Session) == 0 {
			continue
		}
		var group []Peer
		for _, id := range c.Session {
			for _, p := range c.Peers {
				if p.ID == id {
					group = append(group, p)
					break
				}
			}
		}
		if len(group) != len(c.Session) {
			continue
		}
		ready := true
		for _, p := range group {
			ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
			_, _, e := r.request(ctx, p, "GET", "/v3/tip", "", nil, 0)
			cancel()
			if e != nil {
				ready = false
				break
			}
		}
		if !ready {
			if online {
				r.event("waiting", "Session peer disconnected")
			}
			online = false
			continue
		}
		if online || !r.session.TryLock() {
			continue
		}
		if strings.Join(r.Config().Session, ",") == key && !r.Conflict() {
			r.event("info", "Session peers reachable")
			_ = r.sync(group)
		}
		online = true
		r.session.Unlock()
	}
}
