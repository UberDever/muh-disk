package replica

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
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

func TestScaleBrowseDuringCheckout(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "dir/read.me", "ok")
	putFile(t, r, "dir/other.txt", "local")
	must(t, r.SelectAll())
	must(t, r.SubmitSelection())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	// A matched checkpoint must not queue work or block previews.
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	must(t, r.ResumeCheckout())
	if len(r.checkout) != 0 {
		t.Fatal("unnecessary checkout")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	shown := make(chan []WorkFile, 1)
	done := make(chan error, 1)
	go func() {
		_, e := r.BrowseContext(ctx, "dir", func(rows []WorkFile) { shown <- rows; cancel() }, nil)
		done <- e
	}()
	select {
	case rows := <-shown:
		if len(rows) != 2 || rows[0].State != Checking {
			t.Fatal(rows)
		}
	case <-ctx.Done():
		t.Fatal("preview waited on checkout")
	}
	if e := <-done; !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}

func TestScaleGitPackExcludesKnownHistory(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	data := make([]byte, 1<<20)
	rand.New(rand.NewSource(42)).Read(data)
	must(t, a.db.Commit(map[string]*[]byte{"old.txt": &data}, "a"))
	base, full, e := a.db.Pack()
	must(t, e)
	must(t, b.db.Import(base, full))
	must(t, b.db.Merge(base, "b", 0, true))
	small := []byte("new")
	must(t, a.db.Commit(map[string]*[]byte{"new.txt": &small}, "a"))
	id, pack, e := a.db.PackSince("HEAD", []string{base})
	must(t, e)
	if len(pack) == 0 || len(pack) > 4096 {
		t.Fatalf("incremental pack %d", len(pack))
	}
	must(t, b.db.Import(id, pack))
	must(t, b.db.Merge(id, "b", 0, true))
	entries, e := b.db.Entries("HEAD")
	must(t, e)
	if !bytes.Equal(entries["old.txt"], data) || !bytes.Equal(entries["new.txt"], small) {
		t.Fatal("incomplete tree")
	}
	_, none, e := a.db.PackSince(base, []string{id})
	must(t, e)
	if len(none) != 0 {
		t.Fatal("sent already known history")
	}
	t.Logf("initial %d, incremental %d", len(full), len(pack))
}

func TestScaleReusesBlockTLS(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	content := bytes.Repeat([]byte("abcd"), chunkSize)
	n, raw, e := a.describeBlob("x.jpg", bytes.NewReader(content), "")
	must(t, e)
	var requests, connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		requests.Add(1)
		w.Header().Set("Muh-MIME", a.wireSignature(q.URL.Path))
		if strings.HasSuffix(q.URL.Path, n.Manifest) {
			w.Write(raw)
		} else {
			w.Write(content[:chunkSize])
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{a.cert}, MinVersion: tls.VersionTLS13, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { connections.Add(1); return nil, nil }}
	server.StartTLS()
	defer server.Close()
	p := peerFor(a)
	p.Address = server.Listener.Addr().String()
	_, e = b.streamBlob(t.Context(), n, []Peer{p}, io.Discard, func(int64) {})
	must(t, e)
	if requests.Load() != 5 || connections.Load() != 1 {
		t.Fatalf("%d requests, %d connections", requests.Load(), connections.Load())
	}
}

func TestScaleGroupedPaths(t *testing.T) {
	root, e := os.OpenRoot(t.TempDir())
	must(t, e)
	defer root.Close()
	s := treeSnapshot{entries: map[string][]byte{"d/n/f.txt": nil, "top.txt": nil}, drafts: map[string]Draft{"pending/other.md": {}}}
	for i := range 1000 {
		s.entries[fmt.Sprintf("d/%d/%d.md", i, i)] = nil
	}
	grouped := s
	grouped.groupPaths()
	for _, dir := range []string{"", "d", "d/n", "pending", "d/988", "empty"} {
		got, e := grouped.directoryItems(root, dir)
		must(t, e)
		want, e := s.directoryItems(root, dir)
		must(t, e)
		if len(got) != len(want) {
			t.Fatal(dir, len(got), len(want))
		}
		for p, f := range want {
			if got[p] != f {
				t.Fatal(dir, p)
			}
		}
	}
}

func TestScaleRejectOversizeBeforeStageRead(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "large.zip", "")
	if e := os.Truncate(filepath.Join(r.Folder, "large.zip"), maxBlobSize+1); e != nil {
		t.Skip(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if e := r.SelectAllContext(ctx); e == nil || !strings.Contains(e.Error(), "manifest limit") {
		t.Fatal(e)
	}
}
