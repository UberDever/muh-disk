package content

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/UberDever/muh-disk/native/internal/metadataformat"
	"github.com/ipfs/go-cid"
)

type Tip struct {
	// Slot identifies a daily scheduled publication. Older peers ignore it.
	Slot   int64 `json:",omitempty"`
	Commit string
	CID    string
}

type Hooks struct {
	Allow    func(peerID string) bool
	Head     func(context.Context) (Tip, error)
	Announce func(ctx context.Context, peerID string, tip Tip) error
}

func (t Tip) valid() bool {
	return validHex(t.Commit, 40) && ValidCID(t.CID)
}

const maxPackBytes = 512 << 20

// A failed TLS handshake has no authenticated device identity. net/http's
// default message includes the remote socket even when we never learn a name.
type listenerLog struct{}

func (listenerLog) Write(line []byte) (int, error) {
	message := strings.TrimSpace(string(line))
	if strings.HasPrefix(message, "http: TLS handshake error from ") {
		message = "Peer TLS handshake failed before authentication"
	}
	log.Print(message)
	return len(line), nil
}

func (n *Node) Serve(ctx context.Context, ln net.Listener, h Hooks) error {
	if h.Allow == nil || h.Head == nil || h.Announce == nil {
		ln.Close()
		return errors.New("incomplete peer handlers")
	}
	trustedPeer := func(r *http.Request) (string, bool) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) != 1 {
			return "", false
		}
		id, err := certID(r.TLS.PeerCertificates[0])
		return id, err == nil && h.Allow(id)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ipfs/{cid}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseCID(r.PathValue("cid"))
		if !ok {
			http.Error(w, "invalid CID", http.StatusBadRequest)
			return
		}
		data, err := n.servedBlock(r.Context(), id, r.URL.Query().Get("root"))
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "unavailable block", http.StatusInternalServerError)
			return
		}
		// Reading a retained block can take time. Check again before sending
		// the bytes in case the worktree or its peer list changed meanwhile.
		if _, ok := trustedPeer(r); !ok {
			http.Error(w, "repository or pairing changed", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.ipld.raw")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)
	})
	mux.HandleFunc("GET /muh-disk/v1/head", func(w http.ResponseWriter, r *http.Request) {
		tip, err := h.Head(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(tip)
	})
	mux.HandleFunc("POST /muh-disk/v1/publish", func(w http.ResponseWriter, r *http.Request) {
		tip := Tip{Commit: r.URL.Query().Get("commit"), CID: r.URL.Query().Get("cid")}
		if slot := r.URL.Query().Get("slot"); slot != "" {
			value, err := strconv.ParseInt(slot, 10, 64)
			if err != nil || value <= 0 {
				http.Error(w, "invalid schedule slot", http.StatusBadRequest)
				return
			}
			tip.Slot = value
		}
		if !tip.valid() {
			http.Error(w, "invalid tip", http.StatusBadRequest)
			return
		}
		defer r.Body.Close()
		stored, err := n.Add(r.Context(), http.MaxBytesReader(w, r.Body, maxPackBytes))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if stored != tip.CID {
			http.Error(w, "pack content does not match advertised CID", http.StatusBadRequest)
			return
		}
		id, _ := certID(r.TLS.PeerCertificates[0])
		if err := h.Announce(r.Context(), id, tip); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if metadataEndpoint(r.URL.Path) {
			// Discovery shows the name and format before the user grants trust.
			n.advertiseName(w.Header())
			w.Header().Set(metadataformat.HTTPHeader, metadataformat.Current)
		}
		if id, ok := trustedPeer(r); ok {
			if metadataEndpoint(r.URL.Path) {
				if err := checkFormatHeader(r.Header); err != nil {
					http.Error(w, err.Error(), http.StatusConflict)
					return
				}
				n.learnName(id, r.Header)
			}
			mux.ServeHTTP(w, r)
			return
		}
		http.Error(w, "unpaired device: add this device on the receiving peer", http.StatusForbidden)
	})
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{n.cert}, ClientAuth: tls.RequestClientCert}
	srv := &http.Server{
		ErrorLog: log.New(listenerLog{}, "", 0), Handler: guard, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 20 * time.Minute,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	err := srv.Serve(tls.NewListener(ln, cfg))
	if errors.Is(err, http.ErrServerClosed) && ctx.Err() != nil {
		return nil
	}
	return err
}

// Keep retry causes useful in normal and verbose logs without exposing socket
// endpoints, request URLs, or the IP of the DNS resolver.
func networkCause(err error) error {
	switch e := err.(type) {
	case *url.Error:
		return networkCause(e.Err)
	case *net.OpError:
		return networkCause(e.Err)
	case *net.DNSError:
		return &lookupError{e}
	}
	return err
}

type lookupError struct{ *net.DNSError }

func (e *lookupError) Error() string { return "peer address lookup failed" }
func (e *lookupError) Unwrap() error { return e.DNSError }

// RefreshPeerName reads only the response headers from the pinned peer. The
// usual metadata handler learns its name even before reciprocal pairing.
func (n *Node) RefreshPeerName(ctx context.Context, p Peer) {
	resp, err := n.request(ctx, p, http.MethodHead, "/muh-disk/v1/head", nil)
	if err == nil {
		resp.Body.Close()
	}
}

func (n *Node) request(ctx context.Context, p Peer, method, path string, body io.Reader) (*http.Response, error) {
	client, err := n.client(ctx, p)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+p.Address+path, body)
	if err != nil {
		return nil, err
	}
	metadata := metadataEndpoint(req.URL.Path)
	if metadata {
		n.advertiseName(req.Header)
		req.Header.Set(metadataformat.HTTPHeader, metadataformat.Current)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, networkCause(err)
	}
	if metadata {
		n.learnName(p.ID, resp.Header) // The transport already verified the pinned key.
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("peer %s: %s: %s", p.Label(), resp.Status, strings.TrimSpace(string(detail)))
	}
	if metadata {
		if err := checkFormatHeader(resp.Header); err != nil {
			resp.Body.Close()
			return nil, err
		}
	}
	return resp, nil
}

func metadataEndpoint(path string) bool {
	return path == "/muh-disk/v1/head" || path == "/muh-disk/v1/publish"
}

func checkFormatHeader(h http.Header) error {
	values := h.Values(metadataformat.HTTPHeader)
	if len(values) == 0 {
		return metadataformat.Check(metadataformat.Legacy)
	}
	if len(values) != 1 {
		return errors.New("multiple peer metadata formats specified")
	}
	return metadataformat.Check(values[0])
}

// A block can take a long time on a slow link. Reset the inactivity timer
// after each read, including the final bytes returned alongside EOF.
type blockReader struct {
	r       io.Reader
	timer   *time.Timer
	timeout time.Duration
}

func (b blockReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		b.timer.Reset(b.timeout)
	}
	return n, err
}

func (n *Node) fetchBlock(ctx context.Context, p Peer, c cid.Cid, root string) ([]byte, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := n.blockIdleTimeout
	timer := time.AfterFunc(idle, func() {
		cancel(fmt.Errorf("sent no block data for %s", idle))
	})
	defer timer.Stop()
	resp, err := n.request(ctx, p, http.MethodGet, "/ipfs/"+c.String()+"?format=raw&root="+url.QueryEscape(root), nil)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		return nil, networkCause(err)
	}
	defer resp.Body.Close()
	timer.Reset(idle)
	reader := blockReader{r: resp.Body, timer: timer, timeout: idle}
	data, err := io.ReadAll(io.LimitReader(reader, maxBlockSize+1))
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		return nil, networkCause(err)
	}
	if err := checked(c, data); err != nil {
		return nil, networkCause(err)
	}
	return data, nil
}

func (n *Node) Head(ctx context.Context, p Peer) (Tip, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := n.request(ctx, p, http.MethodGet, "/muh-disk/v1/head", nil)
	if err != nil {
		return Tip{}, networkCause(err)
	}
	defer resp.Body.Close()
	var tip Tip
	if err = json.NewDecoder(io.LimitReader(resp.Body, 2048)).Decode(&tip); err != nil {
		return Tip{}, networkCause(err)
	}
	if tip != (Tip{}) && !tip.valid() {
		return Tip{}, errors.New("invalid peer tip")
	}
	return tip, nil
}

// Announce uploads the pack in this connection. The receiver can later
// integrate it even if the sending laptop has gone offline.
func (n *Node) Announce(ctx context.Context, p Peer, tip Tip) error {
	if !tip.valid() {
		return errors.New("invalid commit or pack CID")
	}
	// Check the receiver before uploading, including legacy receivers that
	// ignore request headers. A successful old response identifies format 1.
	if _, err := n.Head(ctx, p); err != nil {
		return err
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() { writer.CloseWithError(n.Write(ctx, tip.CID, writer, nil)) }()
	query := url.Values{"commit": {tip.Commit}, "cid": {tip.CID}}
	if tip.Slot > 0 {
		query.Set("slot", strconv.FormatInt(tip.Slot, 10))
	}
	resp, err := n.request(ctx, p, http.MethodPost, "/muh-disk/v1/publish?"+query.Encode(), reader)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
