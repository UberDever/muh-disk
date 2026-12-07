package engine

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/content"
)

func testRepo(t *testing.T, name string) *Engine {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	root := filepath.Join(t.TempDir(), name)
	if err = Create(root, name, port); err != nil {
		t.Fatal(err)
	}
	e, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}
func startServer(t *testing.T, e *Engine, ctx context.Context) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- e.Serve(ctx) }()
	addr := fmt.Sprintf("127.0.0.1:%d", e.view().Port)
	for deadline := time.Now().Add(5 * time.Second); ; {
		if _, err := content.Probe(ctx, addr); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("listener %s did not start", addr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}
func TestOfflineCommitManualPullAndReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, b := testRepo(t, "laptop"), testRepo(t, "phone")
	cmd := func(e *Engine, args ...string) string {
		t.Helper()
		out, err := e.Do(ctx, args...)
		if err != nil {
			t.Fatalf("%v: %s: %v", args, out, err)
		}
		return out
	}
	// This fixture verifies that a small text file travels inside Git while
	// the photo is manually pulled.
	cmd(a, "repo", "rules", "--mime", "image/*", "--min-bytes", "0")
	for _, pair := range [][2]*Engine{{a, b}, {b, a}} {
		remote := pair[1]
		cmd(pair[0], "peer", "pair", fmt.Sprintf("127.0.0.1:%d#%s", remote.view().Port, remote.node.ID()))
	}
	note := filepath.Join(a.root, "note.txt")
	photo := bytes.Repeat([]byte{0x89, 0x50, 0x4e, 0x47}, 180000)
	if err := os.WriteFile(filepath.Join(a.root, "photo.jpg"), photo, 0600); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"first", "second"} {
		if err := os.WriteFile(note, []byte(version), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Do(ctx, "repo", "commit"); err == nil || !a.view().Commit {
			t.Fatal("offline commit should remain queued")
		}
	}
	// Editing after pressing Commit must not change the staged version.
	if err := os.WriteFile(note, []byte("third"), 0600); err != nil {
		t.Fatal(err)
	}
	startServer(t, a, ctx)
	startServer(t, b, ctx)
	if err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// The receiver must discover the deposited pack on its next ordinary
	// daemon pass, even with no schedule and without an explicit fetch.
	if err := b.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(b.view().Incoming) != 0 {
		t.Fatal("daemon left received publication pending")
	}
	data, err := os.ReadFile(filepath.Join(b.root, "note.txt"))
	if err != nil || string(data) != "second" {
		t.Fatalf("staging boundary: %q, %v", data, err)
	}
	if _, err = os.Stat(filepath.Join(b.root, "photo.jpg")); !os.IsNotExist(err) {
		t.Fatal("metadata fetch materialized photo")
	}
	list := cmd(b, "blob", "list")
	if !strings.Contains(list, "photo.jpg") {
		t.Fatal(list)
	}
	cmd(b, "blob", "pull", "photo.jpg")
	data, err = os.ReadFile(filepath.Join(b.root, "photo.jpg"))
	if err != nil || !bytes.Equal(data, photo) {
		t.Fatal("wrong media", err)
	}
	// Repeating after an already-materialized file must finish and keep a single receipt.
	cmd(b, "blob", "pull", "photo.jpg")
	cmd(b, "repo", "push")
	cmd(a, "repo", "fetch")
	s, err := a.Snapshot()
	if err != nil || len(s.Receipts) != 1 || s.Receipts[0].Device != b.node.ID() || s.Receipts[0].Path != "photo.jpg" {
		t.Fatalf("receipt %+v, %v", s.Receipts, err)
	}
}
