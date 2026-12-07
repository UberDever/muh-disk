package main

import (
	"context"
	"testing"
	"time"
)

func daemonTestEvent[T comparable](t *testing.T, events <-chan T, expected T) {
	t.Helper()
	select {
	case got := <-events:
		if got != expected {
			t.Fatalf("got %v, want %v", got, expected)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %v", expected)
	}
}

func TestDaemonStopsBeforeNewServiceOwnsRepositories(t *testing.T) {
	log := make(chan string, 8)
	done := make(chan int64, 8)
	release := make(chan struct{})
	var calls int
	w := daemonWorker{
		cycle: func(ctx context.Context) {
			calls++
			log <- "pass"
			if calls == 1 {
				<-ctx.Done()
				log <- "cancelled"
				<-release
			}
		},
		end: func() { log <- "stopped" }, done: func(n int64) { done <- n },
	}
	w.signal(true, 1)
	daemonTestEvent(t, log, "pass")
	w.signal(true, 2)
	w.signal(false, 3)
	daemonTestEvent(t, log, "cancelled")
	w.signal(true, 4)
	w.signal(true, 5)
	close(release)
	daemonTestEvent(t, done, 1)
	daemonTestEvent(t, log, "stopped")
	daemonTestEvent(t, log, "pass")
	daemonTestEvent(t, done, 5)
}
