//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"time"
)

var errRepoBusy = errors.New("this repository is busy; check daemon status")

// Each worker has the same owner socket and command interface as daemon run.
// A service manager may supervise this single foreground process for all repos.
type repoWorker struct {
	cancel    context.CancelFunc
	done      chan workerExit
	lastError string
	stoppedAt os.FileInfo
}

type workerExit struct {
	err       error
	stoppedAt os.FileInfo
}

type daemonLog struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *daemonLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func serveRegistry(parent context.Context, diag io.Writer, interval time.Duration) error {
	dir, err := registryDir()
	if err != nil {
		return err
	}
	address, err := controlAddress(dir)
	if err != nil {
		return err
	}
	address.Name += "-all"
	owner, err := lockRepo(address)
	if errors.Is(err, syscall.EADDRINUSE) {
		return errors.New("a daemon is already serving this registry")
	}
	if err != nil {
		return err
	}
	defer owner.Close()

	ctx, cancel := context.WithCancel(parent)
	var group sync.WaitGroup
	defer func() { cancel(); group.Wait() }()
	log := &daemonLog{w: diag}
	workers := map[string]*repoWorker{}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	var registryError string
	fmt.Fprintln(log, "Watching repositories in", dir)
	for {
		roots, err := registeredRoots()
		if err != nil {
			if err.Error() != registryError {
				fmt.Fprintln(log, "Reading repository list:", err)
				registryError = err.Error()
			}
		} else {
			registryError = ""
			listed := make(map[string]bool, len(roots))
			for _, root := range roots {
				listed[root] = true
				w := workers[root]
				if w == nil {
					w = &repoWorker{}
					workers[root] = w
				}
				if w.done != nil {
					select {
					case exit := <-w.done:
						w.cancel()
						w.done, w.cancel = nil, nil
						w.stoppedAt = exit.stoppedAt
						if exit.err != nil && !errors.Is(exit.err, errRepoBusy) && w.lastError != exit.err.Error() {
							fmt.Fprintf(log, "%s: %v\n", root, exit.err)
							w.lastError = exit.err.Error()
						}
					default:
					}
				}
				if w.stoppedAt != nil {
					entry, err := os.Stat(registrationPath(dir, root))
					if err == nil && (!os.SameFile(entry, w.stoppedAt) || !entry.ModTime().Equal(w.stoppedAt.ModTime())) {
						// A new registration after daemon stop resumes service.
						w.stoppedAt = nil
					}
				}
				if w.done == nil && w.stoppedAt == nil {
					workerCtx, stop := context.WithCancel(ctx)
					done := make(chan workerExit, 1)
					w.done, w.cancel = done, stop
					group.Go(func() {
						var exit workerExit
						addr, err := controlAddress(root)
						if err == nil {
							err = daemon(workerCtx, root, addr, log, func() {
								exit.stoppedAt, _ = os.Stat(registrationPath(dir, root))
							})
						}
						exit.err = err
						done <- exit
					})
				}
			}
			for root, w := range workers {
				if !listed[root] {
					if w.cancel != nil {
						w.cancel()
					}
					delete(workers, root)
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
