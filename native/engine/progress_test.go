package engine

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/content"
)

func TestTransferJobsWhilePeerIsSending(t *testing.T) {
	src, dst := testRepo(t, "provider"), testRepo(t, "receiver")
	data := append(bytes.Repeat([]byte{3}, 256<<10), bytes.Repeat([]byte{4}, 256<<10)...)
	key, err := src.node.Add(t.Context(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	// Stall the second leaf by CID; the DAG reader can prefetch it before
	// progress for the first leaf reaches the receiver.
	last, err := content.Hash(t.Context(), bytes.NewReader(data[256<<10:]))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var waiting sync.Once
	blocked := make(chan struct{})
	stateDir := filepath.Dir(src.statePath)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		block := path.Base(r.URL.Path)
		if block == last {
			waiting.Do(func() { close(blocked) })
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
			return
		}
		if !content.ValidCID(block) {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(stateDir, "blocks", block[len(block)-3:len(block)-1], block))
	}))
	seed, err := os.ReadFile(filepath.Join(stateDir, "identity.key"))
	if err != nil {
		t.Fatal(err)
	}
	keypair := ed25519.NewKeyFromSeed(seed)
	cert := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, keypair.Public(), keypair)
	if err != nil {
		t.Fatal(err)
	}
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: keypair}}, MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()

	const name = "photo.jpg"
	if err := dst.update(func(s *record) {
		s.Peers = []content.Peer{{ID: src.node.ID(), Address: srv.Listener.Addr().String()}}
		s.Jobs = []Job{{Path: name, CID: key, Size: int64(len(data)), State: "queued"}}
	}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, ack, err := dst.deliver(ctx, name, "", nil, nil)
		if ack != nil && err == nil {
			err = errors.New("paused transfer completed")
		}
		done <- err
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("peer never requested the final block")
	}
	for {
		j := dst.TransferJobs()[0]
		if j.State != "transferring" || j.ACKKnown || j.Acknowledged {
			t.Fatalf("premature completion: %+v", j)
		}
		if j.TransferPhase == "receiving" && j.ReceivedBytes == 256<<10 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("missing live byte count: %+v", j)
		case <-time.After(time.Millisecond * 5):
		}
	}
	if _, err := os.Stat(filepath.Join(dst.root, name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial published: %v", err)
	}
	if _, err := dst.QueueJob(ctx, "pause", name); err != nil {
		t.Fatal(err)
	}
	j := dst.TransferJobs()[0]
	if j.State != "paused" || j.ReceivedBytes != 0 || j.TransferPhase != "" || j.Acknowledged {
		t.Fatalf("paused job exposes stale progress: %+v", j)
	}
}

func TestCloseCancelsForegroundFetch(t *testing.T) {
	e, peer := testRepo(t, "fetcher"), testRepo(t, "peer")
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if _, err = e.Do(t.Context(), "peer", "pair", ln.Addr().String()+"#"+peer.node.ID()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.Do(t.Context(), "repo", "fetch"); done <- err }()
	// The peer accepts TCP but never replies to the TLS handshake.
	if err = ln.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	closed := make(chan error, 1)
	go func() { closed <- e.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close waited for the peer timeout")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted fetch: %v", err)
	}
}
