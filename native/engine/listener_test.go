package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/content"
)

func TestIndependentRepositoryListeners(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	start := func(e *Engine) (string, func()) {
		t.Helper()
		ln, err := e.Listen(ctx)
		if err != nil {
			t.Fatal(err)
		}
		run, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := e.ServeListener(run, ln); err != nil {
				t.Errorf("serve %s: %v", e.root, err)
			}
		}()
		shutdown := func() {
			stop()
			<-done
		}
		t.Cleanup(shutdown)
		return fmt.Sprintf("127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port), shutdown
	}
	verify := func(address, expectedID string) {
		t.Helper()
		id, err := content.Probe(ctx, address)
		if err != nil || id != expectedID {
			t.Fatalf("probe %s: got ID %s, error %v, want %s", address, id, err, expectedID)
		}
	}

	first := testRepo(t, "photos")
	a, stopFirst := start(first)
	second := testRepo(t, "music")
	b, _ := start(second)
	verify(a, first.node.ID())
	verify(b, second.node.ID())
	if a == b || first.node.ID() == second.node.ID() {
		t.Fatal("expected independent ports and repository identities")
	}
	if duplicate, err := first.Listen(ctx); !errors.Is(err, syscall.EADDRINUSE) {
		if duplicate != nil {
			duplicate.Close()
		}
		t.Fatalf("binding an active repo twice: %v", err)
	}

	stopFirst()
	verify(b, second.node.ID())
	before := first.view().Port
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(first.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	if port := reopened.view().Port; port != before {
		t.Fatalf("persisted port changed from %d to %d", before, port)
	}
	c, _ := start(reopened)
	verify(c, first.node.ID())
}

func TestCancelledServeReleasesPreboundListener(t *testing.T) {
	repo := testRepo(t, "offline")
	ctx, cancel := context.WithCancel(t.Context())
	ln, err := repo.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := repo.ServeListener(ctx, ln); err != nil {
		t.Fatal(err)
	}
	next, err := repo.Listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
	if ln, err := repo.Listen(ctx); !errors.Is(err, context.Canceled) {
		if ln != nil {
			ln.Close()
		}
		t.Fatalf("Listen with cancelled context: %v", err)
	}
}
