package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/engine"
)

func TestColdDaemonRunsSchedulesAndReleasesListenersOnStop(t *testing.T) {
	now := time.Date(2026, 12, 8, 21, 30, 0, 0, time.FixedZone("test", 4*60*60))
	first := runtimeRepo(t, availablePort(t))
	second := runtimeRepo(t, availablePort(t))
	roots := []string{first, second}

	// Configure on one app launch, then start with a fresh process registry.
	previous := repoRuntime{paused: true, clock: func() time.Time { return now }}
	s, _ := activate(t, &previous, first)
	if _, err := s.repo.Do(t.Context(), "schedule", "set", "21:30"); err != nil {
		t.Fatal(err)
	}
	if day := s.repo.ScheduleStatus().NextDay; day != "2026-12-08" {
		t.Fatalf("device timezone was not applied: %s", day)
	}
	previous.stopAll()

	r := repoRuntime{paused: true}
	defer r.stopAll()
	offline := func(ctx context.Context) (context.Context, error) {
		return engine.WithLAN(ctx), nil
	}
	run := func() []engine.ScheduleStatus {
		schedules, retry, err := r.cycle(t.Context(), func() ([]string, error) { return roots, nil }, now, offline, func() {})
		if err != nil || retry != 0 {
			t.Fatalf("unexpected idle retry %v or error %v", retry, err)
		}
		return schedules
	}
	schedules := run()
	if len(schedules) != 2 || schedules[0].State != "Waiting" || schedules[1].At != "" {
		t.Fatalf("headless work did not process the due schedule: %+v", schedules)
	}
	a, ast := activate(t, &r, first)
	b, bst := activate(t, &r, second)
	reachable(t, ast)
	reachable(t, bst)

	r.suspend()
	for _, st := range []engine.Status{ast, bst} {
		if _, problem, serving := r.info(st.Root); serving || problem != "" {
			t.Fatalf("suspended listener %s: serving=%t, error=%q", st.Root, serving, problem)
		}
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", st.Port), time.Second)
		if err == nil {
			c.Close()
			t.Fatal("listener survived stop")
		}
	}
	local, _ := activate(t, &r, first)
	if local != a || r.get(first).serving {
		t.Fatal("opening settings restarted the manually stopped listener")
	}
	if _, err := local.repo.Do(t.Context(), "schedule", "off"); err != nil {
		t.Fatalf("local settings unavailable after stop: %v", err)
	}
	schedules = run()
	if len(schedules) != 2 || !nextDaemonAlarm(now, schedules).IsZero() {
		t.Fatalf("disabled schedules still request wakeups: %+v", schedules)
	}
	if r.get(first).session != a || r.get(second).session != b {
		t.Fatal("restart replaced an existing open worktree")
	}
	reachable(t, ast)
	reachable(t, bst)
}

func TestDaemonSkipsMissingFolderAndReadsCurrentEnrollments(t *testing.T) {
	var r repoRuntime
	defer r.stopAll()
	good := runtimeRepo(t, availablePort(t))
	missing := filepath.Join(t.TempDir(), "deleted")
	roots := []string{missing, good}
	cycle := func() {
		t.Helper()
		schedules, retry, err := r.cycle(t.Context(), func() ([]string, error) { return roots, nil }, time.Now(), nil, func() {})
		if (len(roots) == 1) != (retry == 0) {
			t.Fatalf("unexpected listener retry %v for %v", retry, roots)
		}
		if err != nil || len(schedules) != 1 {
			t.Fatalf("healthy repository unavailable: %v, %v", schedules, err)
		}
	}
	cycle()
	if r.get(missing).err == nil || !r.get(good).serving {
		t.Fatal("missing repo blocked healthy listener")
	}
	r.ops.Lock()
	roots = []string{good}
	if err := r.remove(missing); err != nil {
		r.ops.Unlock()
		t.Fatal(err)
	}
	r.ops.Unlock()
	cycle()
	if r.get(missing).err != nil || !r.get(good).serving {
		t.Fatal("forgotten folder reopened")
	}
}

func TestAndroidReceivesPublishedDeletionWhileTransferPassOccupied(t *testing.T) {
	r := &repoRuntime{}
	defer r.stopAll()
	src, ss := activate(t, r, runtimeRepo(t, availablePort(t)))
	dst, ds := activate(t, r, runtimeRepo(t, availablePort(t)))
	one, two := fmt.Sprintf("127.0.0.1:%d#%s", ss.Port, ss.ID), fmt.Sprintf("127.0.0.1:%d#%s", ds.Port, ds.ID)
	do := func(s *session, args ...string) string {
		t.Helper()
		out, err := s.repo.Do(t.Context(), args...)
		if err != nil {
			t.Fatal(out, err)
		}
		return out
	}
	do(src, "peer", "pair", two)
	do(dst, "peer", "pair", one)
	path := filepath.Join(src.root, "sunny.jpg")
	if err := os.WriteFile(path, []byte("media"), 0600); err != nil {
		t.Fatal(err)
	}
	do(src, "repo", "commit")
	wait := func(cond func() bool) {
		end := time.Now().Add(4 * time.Second)
		for time.Now().Before(end) {
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("did not integrate", r.events.list(dst.root))
	}
	list := func() string { return do(dst, "blob", "list") }
	wait(func() bool { return strings.Contains(list(), "sunny.jpg") })
	do(dst, "blob", "pull", "sunny.jpg")
	// Occupy the ordinary pass just as a long receive would.
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		dst.withPass(t.Context(), func(ctx context.Context) { close(started); <-release })
	}()
	<-started
	defer func() { close(release); <-done }()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	do(src, "repo", "commit", "--delete", "sunny.jpg")
	wait(func() bool { return !strings.Contains(list(), "sunny.jpg") })
	if _, err := os.Stat(filepath.Join(dst.root, "sunny.jpg")); err != nil {
		t.Fatal("lost local media", err)
	}
}

func TestPersistedTransferBackoffResetsWhenPaused(t *testing.T) {
	root := runtimeRepo(t, availablePort(t))
	name := filepath.Join(root, ".git/muh-disk-native/state.json")
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	state["Jobs"] = json.RawMessage(`[{"Path":"photo.jpg","State":"waiting"}]`)
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var r repoRuntime
	defer r.stopAll()
	s, _ := activate(t, &r, root)
	for _, seconds := range []int{15, 30, 60, 120, 240, 480, 900, 900} {
		if got := s.nextWorkDelay(); got != time.Duration(seconds)*time.Second {
			t.Fatalf("waiting transfer delay %v, want %ds", got, seconds)
		}
	}
	if _, err := s.repo.QueueJob(t.Context(), "pause", "photo.jpg"); err != nil {
		t.Fatal(err)
	}
	if got := s.nextWorkDelay(); got != 0 {
		t.Fatalf("paused transfer still polls after %v", got)
	}
}
