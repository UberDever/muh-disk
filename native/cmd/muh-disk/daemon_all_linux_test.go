//go:build linux

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/engine"
)

func TestDaemonAllServesNewRegistrationsAndLeavesIndependentDaemonRunning(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	create := func(name string) string {
		t.Helper()
		root := filepath.Join(t.TempDir(), name)
		check(t, run(ctx, []string{"repo", "create", root, "--port", availableTestPort(t)}, io.Discard, io.Discard))
		return root
	}
	external := create("first")
	firstCtx, stopFirst := context.WithCancel(ctx)
	firstDone := make(chan error, 1)
	go func() { firstDone <- run(firstCtx, []string{"-C", external, "daemon", "run"}, io.Discard, io.Discard) }()
	defer func() { stopFirst(); <-firstDone }()
	waitServing(t, ctx, external, true)

	a := create("second")
	allCtx, stopAll := context.WithCancel(ctx)
	allDone := make(chan error, 1)
	go func() { allDone <- serveRegistry(allCtx, io.Discard, 20*time.Millisecond) }()
	defer stopAll()
	waitServing(t, ctx, a, true)
	b := create("third")
	waitServing(t, ctx, b, true)
	replacement := filepath.Join(t.TempDir(), "replacement")
	if err := engine.Create(replacement, "new owner", 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(a, filepath.Join(t.TempDir(), "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, a); err != nil {
		t.Fatal(err)
	}
	if out, err := repoCLI(ctx, a, "repo", "open"); err != nil && !strings.Contains(err.Error(), "supervisor") {
		t.Fatalf("reopening replaced repo: %q, %v", out, err)
	}
	addr, err := controlAddress(a)
	if err != nil {
		t.Fatal(err)
	}
	for {
		r, served, err := localRequest(ctx, addr, []string{"whoami"})
		if err == nil && served && strings.HasPrefix(r.Output, "new owner\n") {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("replacement owner did not serve its own identity: %v, %v", r, err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	waitServing(t, ctx, b, true)
	check(t, run(ctx, []string{"-C", a, "repo", "delete"}, io.Discard, io.Discard))
	waitServing(t, ctx, a, false)
	waitServing(t, ctx, b, true)
	stopAll()
	if err := <-allDone; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	waitServing(t, ctx, b, false)
	waitServing(t, ctx, external, true)
}

func waitServing(t *testing.T, ctx context.Context, root string, want bool) {
	t.Helper()
	for {
		err := run(ctx, []string{"-C", root, "daemon", "status"}, io.Discard, io.Discard)
		if (err == nil) == want {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("daemon for %s did not reach running=%v: %v", root, want, err)
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func TestDaemonAllServesReenrollmentAtSamePathBetweenPolls(t *testing.T) {
	for _, tc := range []struct {
		name      string
		stopFirst bool
	}{
		{"while_serving", false},
		{"after_explicit_stop", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			root := filepath.Join(t.TempDir(), "repo")
			command := func(args ...string) error {
				return run(ctx, append([]string{"-C", root}, args...), io.Discard, io.Discard)
			}
			must := func(args ...string) {
				t.Helper()
				check(t, command(args...))
			}
			must("repo", "create")
			const poll = 350 * time.Millisecond
			done := make(chan error, 1)
			go func() { done <- serveRegistry(ctx, io.Discard, poll) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			waitServing(t, ctx, root, true)
			if tc.stopFirst {
				if msg, err := repoCLI(ctx, root, "daemon", "stop"); err != nil || strings.TrimSpace(msg) != "Stopping daemon" {
					t.Fatalf("stop reply: %q, %v", msg, err)
				}
				waitServing(t, ctx, root, false)
				// The supervisor must honor an explicit stop while enrollment is unchanged.
				for until := time.Now().Add(2 * poll); time.Now().Before(until); {
					if command("daemon", "status") == nil {
						t.Fatal("an explicitly stopped repository restarted before re-enrollment")
					}
					time.Sleep(15 * time.Millisecond)
				}
			}
			must("repo", "delete")
			waitServing(t, ctx, root, false)
			must("repo", "create")
			waitServing(t, ctx, root, true)
		})
	}
}
