package content

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Wire up the ordinary TLS client with a real, fingerprinted peer whose HTTP
// handler can stop partway through a response.
func scriptedPeer(t *testing.T, handler http.HandlerFunc) Peer {
	t.Helper()
	n := testNode(t, t.TempDir())
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{n.cert}, MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return Peer{Address: srv.Listener.Addr().String(), ID: n.ID()}
}

func TestTransferFallsBackAfterStalledPeer(t *testing.T) {
	for _, phase := range []string{"headers", "body"} {
		t.Run(phase, func(t *testing.T) {
			src := testNode(t, t.TempDir())
			dst := testNode(t, t.TempDir())
			dst.blockIdleTimeout = 250 * time.Millisecond
			var hits atomic.Int32
			bad := scriptedPeer(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if phase == "body" {
					w.Write([]byte("X"))
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			})
			good := serveNode(t, src, Hooks{Allow: func(id string) bool { return id == dst.ID() }, Head: func(context.Context) (Tip, error) { return Tip{}, nil }, Announce: noopAnnounce})
			// Distinct blocks ensure the remaining requests have to use a peer.
			var want []byte
			for i := range 5 {
				want = append(want, bytes.Repeat([]byte{byte(i + 1)}, chunkSize)...)
			}
			key := cached(t, src, want)
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			var got bytes.Buffer
			if err := dst.WriteTransfer(ctx, "photo.jpg", key, &got, []Peer{bad, good}); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Fatal("incorrect file after failover")
			}
			if n := hits.Load(); n != 1 {
				t.Errorf("retried stalled provider %d times", n)
			}
			// Verified blocks survive the network session and can resume offline.
			if err := dst.WriteTransfer(ctx, "photo.jpg", key, io.Discard, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSlowBlockWithActiveReadsCompletes(t *testing.T) {
	dst := testNode(t, t.TempDir())
	dst.blockIdleTimeout = 300 * time.Millisecond
	data := []byte("slow but active peer")
	c := rawCID(t, data)
	peer := scriptedPeer(t, func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < len(data); i += 4 {
			if i > 0 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
			w.Write(data[i:min(i+4, len(data))])
			w.(http.Flusher).Flush()
		}
	})
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	got, err := dst.fetchBlock(ctx, peer, c, c.String())
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("progressing peer: %q, %v", got, err)
	}
}

func TestOnlyPeerStalledReportsAddress(t *testing.T) {
	n := testNode(t, t.TempDir())
	n.blockIdleTimeout = 200 * time.Millisecond
	p := scriptedPeer(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	err := n.Write(ctx, rawCID(t, []byte("missing")).String(), io.Discard, []Peer{p})
	if err == nil || !strings.Contains(err.Error(), p.Address) || !strings.Contains(err.Error(), "sent no block data") {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.Err() != nil {
		t.Fatal("only the caller deadline stopped the transfer")
	}
}
