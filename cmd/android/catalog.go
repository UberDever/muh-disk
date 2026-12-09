package main

import (
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

// The Activity and JobService share one Android process. Hold mu for the
// lifetime of a job's borrowed (or headless) repo so attach, detach and cold
// startup can never open another instance against the same files.
type mobileCatalog struct {
	mu      sync.Mutex
	live    map[string]*replica.Repo
	journal *replica.Journal
	running atomic.Pointer[archiveAttempt]
}

var deviceRepos mobileCatalog

type archiveAttempt struct {
	repo   *replica.Repo
	cfg    replica.Config
	cancel context.CancelFunc
}

func (c *mobileCatalog) stopArchive(root string) {
	if run := c.running.Load(); run != nil && run.repo.Root == root {
		run.cancel()
	}
}

func (c *mobileCatalog) attach(dir, selected, folder string, journal *replica.Journal) (*replica.Repo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	attached, inactive, err := replica.ReadRegistrations(dir)
	if err != nil {
		return nil, err
	}
	maps.Copy(inactive, attached)
	root, err := inactive.ForFolder(selected, folder)
	if err != nil {
		return nil, err
	}
	if root == "" {
		root = filepath.Join(dir, replica.RandomID())
	}
	if r := c.live[root]; r != nil {
		if r.Folder != folder {
			return nil, errors.New("replica already has a folder")
		}
		return r, nil
	}
	r, err := replica.OpenFolder(root, folder, journal)
	if err != nil {
		return nil, err
	}
	if err := os.Remove(filepath.Join(root, "detached")); err != nil && !os.IsNotExist(err) {
		r.Close()
		return nil, err
	}
	if c.live == nil {
		c.live = make(map[string]*replica.Repo)
	}
	c.live[root] = r
	return r, nil
}

func (c *mobileCatalog) detach(r *replica.Repo) error {
	c.stopArchive(r.Root)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.WriteFile(filepath.Join(r.Root, "detached"), nil, 0600); err != nil {
		return err
	}
	r.Close()
	delete(c.live, r.Root)
	return nil
}

func (c *mobileCatalog) forget(dir, root string) error {
	c.stopArchive(root)
	c.mu.Lock()
	defer c.mu.Unlock()
	return replica.ForgetRegistration(dir, root)
}

func (c *mobileCatalog) close(journal *replica.Journal) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.live {
		r.Close()
	}
	c.live, c.journal = nil, nil
	return journal.CloseDisk()
}

// Zero means the initial observation is due now. A negative time cancels the
// OS job after the last scheduled repository is disabled, detached or forgotten.
func nextArchiveTime(dir string, retry map[string]int64) (int64, error) {
	attached, _, err := replica.ReadRegistrations(dir)
	if err != nil {
		return 0, err
	}
	next := int64(-1)
	for root, cfg := range attached {
		if cfg.ArchiveFolder == "" || cfg.ArchiveDays <= 0 {
			continue
		}
		at := max(0, cfg.ArchiveNextRun)
		if backoff := retry[root]; backoff > 0 && at <= time.Now().Unix() {
			at = backoff
		}
		if next < 0 || at < next {
			next = at
		}
	}
	return next, nil
}

func (c *mobileCatalog) scheduledArchives(ctx context.Context, dataDir string, schedule func(int64) error) (err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Join(dataDir, "repositories")
	attached, _, err := replica.ReadRegistrations(dir)
	if err != nil {
		return err
	}
	journal := c.journal
	if journal == nil {
		journal = new(replica.Journal)
		if err := journal.StartDisk(filepath.Join(dataDir, "logs")); err != nil {
			log.Print(err)
		}
		defer func() { err = errors.Join(err, journal.CloseDisk()) }()
	}
	retry := make(map[string]int64)
	for root, cfg := range attached {
		if err := ctx.Err(); err != nil {
			return err
		}
		if cfg.ArchiveFolder == "" || cfg.ArchiveDays <= 0 || cfg.ArchiveNextRun > time.Now().Unix() {
			continue
		}
		if err := c.archive(ctx, root, journal); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !errors.Is(err, context.Canceled) {
				journal.Add(root, "error", "Scheduled archive: "+err.Error())
			}
		}
		// If a missing mount or a concurrent manual run left this repo
		// overdue, give it time to recover before waking the device again.
		retry[root] = time.Now().Add(time.Hour).Unix()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	next, err := nextArchiveTime(dir, retry)
	if err != nil {
		return err
	}
	return schedule(next)
}

func (c *mobileCatalog) archive(ctx context.Context, root string, journal *replica.Journal) error {
	r := c.live[root]
	if r == nil {
		var err error
		r, err = replica.OpenForArchive(root, journal)
		if err != nil {
			return err
		}
		defer r.Close()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.running.Store(&archiveAttempt{r, r.Config(), cancel})
	defer c.running.Store(nil)
	return r.RunArchiveIfDueContext(ctx)
}
