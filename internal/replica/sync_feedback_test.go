package replica

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStatusAndPeerPingDuringGitWrite(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, b.Peer(pa, false))
	b.mu.Lock()
	defer b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { b.Config(); b.StagedCount(); b.ConflictFiles(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Error("drawing commit status waited for Git")
	}
	_, _, err := a.request(ctx, pb, "GET", "/v3/tip", "", nil, 0)
	if err != nil {
		t.Errorf("peer ping waited for Git: %v", err)
	}
}

func TestRepeatSyncReportsPeerResult(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	must(t, a.CommitSync([]Peer{pb}))
	h, _ := a.Heads()
	must(t, a.Sync([]Peer{pb}))
	served := false
	for _, e := range b.log.RecentEvents(b.Root) {
		if e.Message == "Serving Git HEAD "+h[:8]+" to "+pa.Label() {
			served = true
		}
	}
	if !served {
		t.Fatal("Recent events omitted the served HEAD")
	}
	for _, e := range a.log.Events(a.Root, 200) {
		if strings.Contains(e.Message, "up to date") && strings.Contains(e.Message, h[:8]) && strings.Contains(e.Message, pb.Name) {
			return
		}
		if strings.HasPrefix(e.Message, "Sync with") {
			break
		}
	}
	t.Fatalf("repeat sync lacked a result for the peer and HEAD: %v", a.log.Events(a.Root, 4))
}

func TestInterruptedHeadPublication(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		t.Run(fmt.Sprint("accepted=", accepted), func(t *testing.T) {
			a, b := openTest(t, "phone"), openTest(t, "tablet")
			actual := peerFor(b)
			must(t, b.Peer(peerFor(a), false))
			var posts atomic.Int32
			proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				drop := q.Method == "POST" && posts.Add(1) == 1
				if !drop || accepted {
					body, err := io.ReadAll(q.Body)
					if err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
					data, id, err := a.request(q.Context(), actual, q.Method, q.URL.Path, q.Header.Get("Muh-Head"), body, 128<<20)
					if err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
					if !drop {
						w.Header().Set("Muh-MIME", b.wireSignature(q.URL.Path))
						w.Header().Set("Muh-Head", id)
						w.Write(data)
						return
					}
				}
				c, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					c.Close()
				}
			}))
			proxy.TLS = &tls.Config{Certificates: []tls.Certificate{b.cert}, MinVersion: tls.VersionTLS13}
			proxy.StartTLS()
			defer proxy.Close()
			pb := actual
			pb.Address = proxy.Listener.Addr().String()
			must(t, a.Peer(pb, false))
			must(t, a.Add("day.md", strings.NewReader("one")))
			must(t, a.Mark([]string{"day.md"}, "Stage"))
			must(t, a.CommitSync([]Peer{pb}))
			ah, _ := a.Heads()
			bh, _ := b.Heads()
			wantPosts := int32(2)
			if accepted {
				wantPosts = 1
			}
			if ah == "" || ah != bh || posts.Load() != wantPosts {
				t.Fatalf("tips %q %q, posted %d times", ah, bh, posts.Load())
			}
		})
	}
}

func TestSharedFolderBulkSync(t *testing.T) {
	if os.Getenv("MUH_BULK_TEST") != "1" {
		t.Skip("set MUH_BULK_TEST=1 for the 200 MiB transfer")
	}
	a, b := sharedTest(t), sharedTest(t)
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	const files = 157
	const total = 200 << 20
	expected := map[string][32]byte{}
	data := make([]byte, total/files+1)
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < files; i++ {
		name := fmt.Sprintf("photo-%03d.jpg", i)
		n := total / files
		if i < total%files {
			n++
		}
		_, err := io.ReadFull(rng, data[:n])
		must(t, err)
		expected[name] = sha256.Sum256(data[:n])
		must(t, os.WriteFile(filepath.Join(a.Folder, name), data[:n], 0644))
	}
	start := time.Now()
	must(t, a.StageAll())
	t.Logf("stage %s", time.Since(start))
	start = time.Now()
	must(t, a.CommitSync([]Peer{pb}))
	t.Logf("commit and publish %s", time.Since(start))
	start = time.Now()
	must(t, a.Sync([]Peer{pb}))
	t.Logf("repeat sync %s", time.Since(start))
	deadline := time.Now().Add(2 * time.Minute)
	for {
		h, o := b.Heads()
		if h != "" && h == o {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("tablet did not finish")
		}
		time.Sleep(50 * time.Millisecond)
	}
	for name, want := range expected {
		got, err := os.ReadFile(filepath.Join(b.Folder, name))
		must(t, err)
		if sha256.Sum256(got) != want {
			t.Fatal(name)
		}
	}
	t.Logf("verified all %d files and %d bytes", files, total)
}

func TestPublishAckBeforeBlobPlanningFinishes(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	must(t, a.Add("day.jpg", strings.NewReader("picture")))
	must(t, a.Mark([]string{"day.jpg"}, "Stage"))
	queued, resume := make(chan struct{}, 1), make(chan struct{})
	defer close(resume)
	b.log.Notify = func() {
		for _, e := range b.log.Events(b.Root, 1) {
			if e.Message == "Queued day.jpg" {
				select {
				case queued <- struct{}{}:
				default:
				}
				<-resume
			}
		}
	}
	done := make(chan error, 1)
	go func() { done <- a.CommitSync([]Peer{pb}) }()
	select {
	case <-queued:
	case <-time.After(3 * time.Second):
		t.Fatal("transfer never queued")
	}
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("metadata confirmation waited for blob planning")
	}
}

func TestFetchRetriesLostHeadReply(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	must(t, b.CommitSync(nil))
	actual := peerFor(b)
	must(t, b.Peer(peerFor(a), false))
	var gets atomic.Int32
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if gets.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		data, id, err := a.request(q.Context(), actual, "GET", "/v3/head", q.Header.Get("Muh-Head"), nil, 128<<20)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Muh-MIME", b.wireSignature(q.URL.Path))
		w.Header().Set("Muh-Head", id)
		w.Write(data)
	}))
	proxy.TLS = &tls.Config{Certificates: []tls.Certificate{b.cert}, MinVersion: tls.VersionTLS13}
	proxy.StartTLS()
	defer proxy.Close()
	pb := actual
	pb.Address = proxy.Listener.Addr().String()
	must(t, a.Peer(pb, false))
	must(t, a.Sync([]Peer{pb}))
	h, _ := a.Heads()
	want, _ := b.Heads()
	if h == "" || h != want {
		t.Fatalf("phone HEAD %q, want %q", h, want)
	}
}

func TestRememberedPeersWaitForManualSync(t *testing.T) {
	if os.Getenv("MUH_BULK_TEST") != "1" {
		t.Skip("waits through the old reconnect interval")
	}
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	must(t, a.CommitSync([]Peer{pb}))
	original, _ := a.Heads()
	must(t, b.Add("private.md", strings.NewReader("local commit")))
	must(t, b.Mark([]string{"private.md"}, "Stage"))
	must(t, b.CommitSync(nil))
	time.Sleep(23 * time.Second)
	if h, _ := a.Heads(); h != original {
		t.Fatal("the phone fetched a new commit without a tap")
	}
	must(t, a.Sync([]Peer{pb}))
	h, _ := a.Heads()
	want, _ := b.Heads()
	if h != want || h == original {
		t.Fatal("manual fetch did not update the phone")
	}
}

func TestMatchingHeadsSyncDuringGitWork(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	a.mu.Lock()
	b.mu.Lock()
	defer a.mu.Unlock()
	defer b.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- a.Sync([]Peer{pb}) }()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("matching heads waited behind unrelated Git work")
	}
}

func TestManualSyncRequeuesMissingBlobOnPeer(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	data := []byte("image")
	must(t, a.Add("day.jpg", bytes.NewReader(data)))
	must(t, a.Mark([]string{"day.jpg"}, "Stage"))
	must(t, os.Remove(filepath.Join(a.blocks, blockID(data))))
	must(t, a.CommitSync([]Peer{pb}))
	b.Control([]string{"day.jpg"}, false)
	_, err := putBlock(a.blocks, data)
	must(t, err)
	must(t, a.Sync([]Peer{pb}))
	waitComplete(t, b)
}
