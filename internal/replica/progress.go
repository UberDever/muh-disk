package replica

import (
	"fmt"
	"sync"
	"time"
)

// The timer must be able to report a slow libgit2 call without taking
// either repository lock. Only active operations own a timer.
type operationProgress struct {
	repo        *Repo
	start       time.Time
	mu          sync.Mutex
	phase       string
	done, total int
	stop        chan struct{}
	stopped     chan struct{}
}

func (r *Repo) progress(phase string, interval time.Duration) *operationProgress {
	p := &operationProgress{repo: r, start: time.Now(), phase: phase, stop: make(chan struct{}), stopped: make(chan struct{})}
	go func() {
		defer close(p.stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-ticker.C:
				p.mu.Lock()
				p.report()
				p.mu.Unlock()
			}
		}
	}()
	return p
}

func (p *operationProgress) close() {
	close(p.stop)
	<-p.stopped
}

func (p *operationProgress) update(phase string, done, total int, announce bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.phase, p.done, p.total = phase, done, total
	if announce {
		p.report()
	}
}

func (p *operationProgress) report() {
	count := ""
	if p.total > 0 {
		count = fmt.Sprintf(" · %d/%d", p.done, p.total)
	}
	p.repo.event("result", fmt.Sprintf("%s%s · %s", p.phase, count, time.Since(p.start).Round(time.Millisecond)))
}
