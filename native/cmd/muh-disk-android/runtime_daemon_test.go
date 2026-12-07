package main

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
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
		schedules, err := r.cycle(t.Context(), func() ([]string, error) { return roots, nil }, now, offline, func() {})
		if err != nil {
			t.Fatal(err)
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
		if _, _, serving := r.info(st.Root); serving {
			t.Fatalf("stopped daemon still serves %s", st.Root)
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
		schedules, err := r.cycle(t.Context(), func() ([]string, error) { return roots, nil }, time.Now(), nil, func() {})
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
