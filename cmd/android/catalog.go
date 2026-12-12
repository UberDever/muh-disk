package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

// The Activity and jobs share one listener and one log writer per device.
// A window owns its repo until it finishes, even if the Activity closes.
type mobileCatalog struct {
	device      *replica.Device
	mu          sync.Mutex
	live        map[string]*replica.Repo
	journal     *replica.Journal
	running     atomic.Pointer[archiveAttempt]
	deviceLog   replica.Journal
	windows     map[string]*syncWindow
	wakeChanged chan struct{}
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

func (c *mobileCatalog) ensureDeviceLocked(dir string, j *replica.Journal, scheduled bool) error {
	if c.device != nil {
		if !scheduled {
			replica.ObserveForegroundWiFi()
		}
		return nil
	}
	var err error
	c.device, err = replica.OpenDevice(dir, j, scheduled)
	return err
}
func (c *mobileCatalog) stopDeviceLocked() {
	if c.device != nil {
		c.device.Close()
		c.device = nil
	}
}

type incomingShare struct {
	from  replica.Peer
	offer replica.Offer
}

func (c *mobileCatalog) attach(dir, selected, folder string, journal *replica.Journal, createRules ...string) (*replica.Repo, error) {
	return c.attachShare(dir, selected, folder, journal, nil, createRules...)
}
func (c *mobileCatalog) attachShare(dir, selected, folder string, journal *replica.Journal, share *incomingShare, createRules ...string) (*replica.Repo, error) {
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
	if err := c.ensureDeviceLocked(dir, journal, false); err != nil {
		return nil, err
	}
	if (share != nil || len(createRules) > 0) && root != "" {
		return nil, errors.New("repository already exists; use Attach repository")
	}
	if root == "" {
		if share == nil && len(createRules) == 0 {
			if _, err := os.Stat(filepath.Join(folder, ".muh-disk", "registry.git", "HEAD")); err != nil {
				return nil, fmt.Errorf("attach repository: %w", err)
			}
		}
		root = filepath.Join(dir, replica.RandomID())
	}
	if r := c.live[root]; r != nil {
		if r.Folder != folder {
			return nil, errors.New("replica already has a folder")
		}
		return r, nil
	}
	var r *replica.Repo
	if w := c.windows[root]; w != nil {
		r = w.repo
		replica.ObserveForegroundWiFi()
		err = r.ResumeCheckout()
	} else if share != nil {
		r, err = c.device.Accept(root, folder, share.from.ID, share.offer)
	} else if len(createRules) > 0 {
		r, err = c.device.OpenFolder(root, folder, false, &createRules[0])
	} else {
		r, err = c.device.OpenFolder(root, folder, false, nil)
	}
	if err != nil {
		return nil, err
	}
	if err := os.Remove(filepath.Join(root, "detached")); err != nil && !os.IsNotExist(err) {
		if c.windows[root] == nil {
			r.Close()
		}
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
	delete(c.live, r.Root)
	if w := c.windows[r.Root]; w != nil {
		w.cancel()
	} else {
		r.Close()
	}
	c.signalWindowsLocked()
	return nil
}

func (c *mobileCatalog) forget(dir, root string) error {
	c.stopArchive(root)
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.windows[root]; w != nil {
		w.cancel()
	}
	c.signalWindowsLocked()
	return replica.ForgetRegistration(dir, root)
}

func (c *mobileCatalog) close(journal *replica.Journal) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for root, r := range c.live {
		if c.windows[root] == nil {
			r.Close()
		}
	}
	c.live, c.journal = nil, nil
	replica.ReleaseForegroundWiFi()
	if c.wakeChanged == nil {
		c.stopDeviceLocked()
		return journal.CloseDisk()
	}
	return nil
}

// Caller holds mu. Promote an active background listener instead of opening
// the same repository a second time when the owner opens the app mid-window.
func (c *mobileCatalog) openForegroundLocked(dir string, journal *replica.Journal) (map[string]*replica.Repo, replica.InactiveRegistrations, error) {
	attached, inactive, err := replica.ReadRegistrations(dir)
	if err != nil {
		return nil, nil, err
	}
	if err = c.ensureDeviceLocked(dir, journal, false); err != nil {
		return nil, nil, err
	}
	active := make(map[string]*replica.Repo)
	for _, root := range slices.Sorted(maps.Keys(attached)) {
		cfg := attached[root]
		r := c.live[root]
		if r == nil {
			if w := c.windows[root]; w != nil {
				r = w.repo
				replica.ObserveForegroundWiFi()
				err = r.ResumeCheckout()
			} else {
				r, err = c.device.OpenFolder(root, cfg.Folder, false, nil)
			}
			if err != nil {
				journal.Add("", "error", "Could not open "+cfg.Name+" · "+err.Error())
				inactive[root] = cfg
				continue
			}
		}
		active[root] = r
	}
	c.live = maps.Clone(active)
	return active, inactive, nil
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
		journal = &c.deviceLog
		if err := journal.StartDisk(filepath.Join(dataDir, "logs")); err != nil {
			log.Print(err)
		}
		if c.wakeChanged == nil {
			defer func() { err = errors.Join(err, journal.CloseDisk()) }()
		}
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
	if r == nil && c.windows[root] != nil {
		r = c.windows[root].repo
	}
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
