package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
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
		check(t, err)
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
	check(t, first.Close())
	reopened := openTestRepo(t, first.root)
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
	check(t, err)
	cancel()
	check(t, repo.ServeListener(ctx, ln))
	next, err := repo.Listen(t.Context())
	check(t, err)
	next.Close()
	if ln, err := repo.Listen(ctx); !errors.Is(err, context.Canceled) {
		if ln != nil {
			ln.Close()
		}
		t.Fatalf("Listen with cancelled context: %v", err)
	}
}

func TestPeerNamesFollowAuthenticatedMetadata(t *testing.T) {
	a, b := onlinePair(t)
	ctx := t.Context()
	stored := a.view().Peers[0]
	probe, err := content.ProbePeer(ctx, stored.Address)
	check(t, err)
	if probe.Name != "pixel" || probe.ID != b.node.ID() || a.view().Peers[0].Name != "" {
		t.Fatalf("unexpected discovery or changed pairing: %+v", probe)
	}
	for _, name := range []string{"pixel", "Pixel #2 📱"} {
		testCommand(t, ctx, b, "repo", "update", "--device", name)
		if got := testCommand(t, ctx, a, "peer", "list"); got != name {
			t.Fatalf("listed %q, want %q", got, name)
		}
		got := testCommand(t, ctx, a, "peer", "list", "--details")
		parsed, err := content.ParseInvitation(got)
		check(t, err)
		if parsed.Name != name || parsed.Address != stored.Address || parsed.ID != stored.ID || b.view().Peers[0].Name != "laptop" {
			t.Fatalf("peer list %q, receiver cached %+v", got, b.view().Peers)
		}
	}
	testCommand(t, ctx, a, "peer", "pair", stored.ListEntry())
	onDisk, err := readRecord(a.statePath)
	check(t, err)
	if got := onDisk.Peers[0].Name; got != "Pixel #2 📱" {
		t.Fatalf("saved name after re-pair: %q", got)
	}
}

func TestOfflinePeerLogsUseSavedName(t *testing.T) {
	e := testRepo(t, "phone")
	other := testRepo(t, "laptop")
	addr := fmt.Sprintf("127.0.0.1:%d", other.view().Port)
	testCommand(t, t.Context(), e, "peer", "pair", "laptop\t"+addr+"#"+other.node.ID())
	var lines []string
	ctx := WithTrace(t.Context(), func(msg string) { lines = append(lines, msg) })
	_, err := e.Do(ctx, "repo", "sync")
	if err == nil {
		t.Fatal("expected unavailable peer")
	}
	lines = append(lines, err.Error(), testCommand(t, t.Context(), e, "repo", "status", "--summary"), testCommand(t, t.Context(), e, "job", "list", "--tag", "metadata"))
	for _, msg := range lines {
		if strings.Contains(msg, addr) || strings.Contains(msg, "127.0.0.1") {
			t.Fatalf("address in operation log: %s", msg)
		}
	}
	if !strings.Contains(err.Error(), "laptop") || !strings.Contains(err.Error(), "refused") {
		t.Fatal(err)
	}
}
