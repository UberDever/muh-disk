package main

import (
	"context"
	"sync"
)

// A Java service can be stopped and restarted while a previous network call
// is unwinding. Wait for its cleanup before giving the repositories to a new run.
type daemonWorker struct {
	mu      sync.Mutex
	working bool
	pending bool
	ending  bool
	ticket  int64
	cancel  context.CancelFunc
	cycle   func(context.Context)
	end     func()
	done    func(int64)
}

func (w *daemonWorker) signal(active bool, ticket int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ticket = ticket
	w.pending = active
	if !active {
		w.ending = true
		if w.cancel != nil {
			w.cancel()
		}
	}
	if !w.working {
		w.working = true
		go w.drain()
	}
}

func (w *daemonWorker) drain() {
	for {
		w.mu.Lock()
		if w.ending {
			w.ending = false
			w.mu.Unlock()
			w.end()
			continue
		}
		if !w.pending {
			w.working = false
			w.mu.Unlock()
			return
		}
		ticket := w.ticket
		ctx, cancel := context.WithCancel(context.Background())
		w.pending = false
		w.cancel = cancel
		w.mu.Unlock()

		w.cycle(ctx)
		cancel()
		w.done(ticket)

		w.mu.Lock()
		w.cancel = nil
		w.mu.Unlock()
	}
}
