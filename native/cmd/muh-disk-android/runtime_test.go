package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/engine"
)

func availablePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func runtimeRepo(t *testing.T, port int) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "repo")
	if err := engine.Create(root, "phone", port); err != nil {
		t.Fatal(err)
	}
	return root
}

func activate(t *testing.T, r *repoRuntime, root string) (*session, engine.Status) {
	t.Helper()
	r.ops.Lock()
	defer r.ops.Unlock()
	s, st, err := r.open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, st
}

func reachable(t *testing.T, st engine.Status) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	id, err := content.Probe(ctx, fmt.Sprintf("127.0.0.1:%d", st.Port))
	if err != nil || id != st.ID {
		t.Fatalf("repo %s on port %d answered %q, wanted %q: %v", st.Root, st.Port, id, st.ID, err)
	}
}

func TestRuntimeKeepsBothListenersAndStopsOnlyRemovedRepo(t *testing.T) {
	var r repoRuntime
	defer r.stopAll()
	first := runtimeRepo(t, availablePort(t))
	a, ast := activate(t, &r, first)
	second := runtimeRepo(t, availablePort(t))
	b, bst := activate(t, &r, second)
	if a == b || ast.ID == bst.ID {
		t.Fatal("repository sessions share identity")
	}
	for _, st := range []engine.Status{ast, bst} {
		reachable(t, st)
	}
	again, _ := activate(t, &r, first)
	if again != a {
		t.Fatal("switching reopened the same engine")
	}
	// Both workers hold Android's single foreground service. Closing the
	// first engine must leave the other worker and listener alive.
	var starts, stops int
	r.service.begin = func(string) error { starts++; return nil }
	r.service.end = func() error { stops++; return nil }
	for _, s := range []*session{a, b} {
		if err := s.acquireService("transfer"); err != nil {
			t.Fatal(err)
		}
		if !s.addWorker() {
			t.Fatal("could not register worker")
		}
		go func() {
			defer s.workersDone.Done()
			<-s.ctx.Done()
			s.releaseService()
		}()
	}
	if err := r.remove(first); err != nil {
		t.Fatal(err)
	}
	if starts != 1 || stops != 0 || b.ctx.Err() != nil {
		t.Fatalf("another session stopped: starts %d, stops %d, ctx %v", starts, stops, b.ctx.Err())
	}
	reachable(t, bst)
	r.stopAll()
	if stops != 1 || b.addWorker() {
		t.Fatalf("shutdown did not drain last worker or allowed new work: %d", stops)
	}
	if _, _, err := r.open(second, nil); err == nil {
		t.Fatal("reopened after shutdown")
	}
}

func TestRuntimeRestoresOtherReposWhenOneFails(t *testing.T) {
	var r repoRuntime
	defer r.stopAll()
	port := availablePort(t)
	first := runtimeRepo(t, port)
	second := runtimeRepo(t, port) // Existing registrations from before multi-repo support.
	_, ast := activate(t, &r, first)
	b, bst := activate(t, &r, second)
	saved, reason, serving := r.info(second)
	if saved != port || reason == "" || serving {
		t.Fatalf("silent legacy collision: %d %q %v", saved, reason, serving)
	}
	if bst.Port != port {
		t.Fatal("existing port was changed without an explicit repair")
	}
	reachable(t, ast)
	absent := filepath.Join(t.TempDir(), "missing")
	if _, _, err := r.open(absent, nil); err == nil {
		t.Fatal("expected unavailable worktree")
	}
	if _, msg, _ := r.info(absent); msg == "" {
		t.Fatal("unavailable worktree not recorded")
	}
	reachable(t, ast)
	if err := r.remove(first); err != nil {
		t.Fatal(err)
	}
	again, st := activate(t, &r, second)
	if again != b {
		t.Fatal("retrying a listener discarded the existing engine")
	}
	reachable(t, st)
}

func TestFailedForegroundStartDoesNotConsumeLease(t *testing.T) {
	failure := errors.New("foreground start denied")
	starts, stops := 0, 0
	g := serviceGroup{begin: func(string) error {
		starts++
		if starts == 1 {
			return failure
		}
		return nil
	}, end: func() error { stops++; return nil }}
	if err := g.acquire("one"); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if err := g.release(); err == nil {
		t.Fatal("failed start consumed lease")
	}
	if err := g.acquire("two"); err != nil {
		t.Fatal(err)
	}
	if err := g.release(); err != nil {
		t.Fatal(err)
	}
	if starts != 2 || stops != 1 {
		t.Fatalf("starts %d stops %d", starts, stops)
	}
}

func TestUnexpectedListenerExitRecordsError(t *testing.T) {
	r := repoRuntime{paused: true}
	defer r.stopAll()
	s, _ := activate(t, &r, runtimeRepo(t, availablePort(t)))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err = ln.Close(); err != nil {
		t.Fatal(err)
	}
	changed := make(chan struct{}, 2)
	r.ops.Lock()
	r.startListener(r.get(s.root), ln, func() { changed <- struct{}{} })
	r.ops.Unlock()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-changed:
			_, problem, serving := r.info(s.root)
			if !serving {
				if problem == "" {
					t.Fatal("unexpected listener failure was discarded")
				}
				return
			}
		case <-deadline:
			t.Fatal("listener did not report its exit")
		}
	}
}
