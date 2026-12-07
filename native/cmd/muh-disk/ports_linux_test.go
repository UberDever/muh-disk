package main

import (
	"context"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/engine"
)

func savedPort(t *testing.T, root string) int {
	t.Helper()
	e, err := engine.Open(root)
	check(t, err)
	defer e.Close()
	s, err := e.Snapshot()
	check(t, err)
	return s.Port
}

func TestManagedPortsAcrossConcurrentEnrollments(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	a, b := filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	start := make(chan struct{})
	results := make(chan error, 2)
	var workers sync.WaitGroup
	for _, root := range []string{a, b} {
		workers.Add(1)
		go func() { defer workers.Done(); <-start; _, err := repoCLI(ctx, root, "repo", "create"); results <- err }()
	}
	close(start)
	workers.Wait()
	close(results)
	for err := range results {
		check(t, err)
	}
	ap, bp := savedPort(t, a), savedPort(t, b)
	if ap == bp || ap < engine.DefaultPort || bp < engine.DefaultPort {
		t.Fatalf("invalid allocated ports %d and %d", ap, bp)
	}
	if out, err := repoCLI(ctx, a, "repo", "create"); err != nil || savedPort(t, a) != ap {
		t.Fatalf("existing repo changed on repeat create %q %v", out, err)
	}
	if _, err := repoCLI(ctx, a, "repo", "update", "--port", strconv.Itoa(bp)); err == nil || !strings.Contains(err.Error(), b) {
		t.Fatalf("accepted inactive repo port / unhelpful error: %v", err)
	}
	if savedPort(t, a) != ap {
		t.Fatal("failed port change mutated repo")
	}
	ln, err := net.Listen("tcp", ":0")
	check(t, err)
	free := ln.Addr().(*net.TCPAddr).Port
	if _, err := repoCLI(ctx, a, "repo", "update", "--port", strconv.Itoa(free)); err == nil {
		ln.Close()
		t.Fatal("accepted live socket collision")
	}
	ln.Close()
	if free == bp || free == ap {
		t.Skip("kernel ephemeral port overlapped test enrollment")
	}
	if _, err := repoCLI(ctx, a, "repo", "update", "--port", strconv.Itoa(free)); err != nil {
		t.Fatal(err)
	}
	if savedPort(t, a) != free || savedPort(t, b) != bp {
		t.Fatal("port repair mutated the wrong repo")
	}
	c := filepath.Join(t.TempDir(), "third")
	if _, err := repoCLI(ctx, c, "repo", "create", "--port", strconv.Itoa(ap)); err != nil {
		t.Fatal(err)
	}
	if savedPort(t, c) != ap {
		t.Fatal("explicitly requested free port ignored")
	}
}
