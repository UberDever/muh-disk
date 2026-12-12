package replica

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

const DefaultArchiveDays = 90
const secondsPerDay int64 = 24 * 60 * 60
const archiveBatchSize = 64

func validArchiveDays(days int) bool {
	return days > 0 && int64(days) <= math.MaxInt64/secondsPerDay
}

// ConfigureArchive stores this device's policy in its private registration.
// Enabling or changing the policy makes a scan immediately due.
func (r *Repo) ConfigureArchive(folder string, days int) error {
	if folder == "" {
		days = 0
	} else {
		if !validArchiveDays(days) {
			return errors.New("enter a positive number of archive days")
		}
		if r.Folder == "" {
			return errors.New("attach a shared repository folder to use the archive")
		}
		dir, err := r.archiveDirectory(folder, true)
		if err != nil {
			return err
		}
		dir.Close()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cfg := r.cfg
	if cfg.ArchiveFolder == folder && cfg.ArchiveDays == days {
		return nil
	}
	cfg.ArchiveFolder, cfg.ArchiveDays = folder, days
	cfg.ArchiveLastRun, cfg.ArchiveNextRun = 0, 0
	if err := r.saveCfg(cfg); err != nil {
		return err
	}
	if folder == "" {
		r.event("result", "Disabled scheduled archive")
	} else {
		r.event("result", fmt.Sprintf("Archive after %d days on this device · %s", days, folder))
	}
	return nil
}

func (r *Repo) RunArchive() error {
	return r.runArchive(context.Background(), false, time.Now())
}

func (r *Repo) RunArchiveIfDue() error {
	return r.RunArchiveIfDueContext(context.Background())
}

// Android can interrupt a scheduled job. The next invocation rechecks any
// already published archive file and resumes from the current Git metadata.
func (r *Repo) RunArchiveIfDueContext(ctx context.Context) error {
	return r.runArchive(ctx, true, time.Now())
}

func (r *Repo) runArchive(caller context.Context, onlyDue bool, now time.Time) error {
	if !r.archiveMu.TryLock() {
		if onlyDue {
			return nil
		}
		return errors.New("archive is already running")
	}
	defer r.archiveMu.Unlock()
	r.mu.Lock()
	cfg := r.cfg
	if err := r.ctx.Err(); err != nil {
		r.mu.Unlock()
		return err
	}
	r.workers.Add(1)
	r.mu.Unlock()
	defer r.workers.Done()
	if cfg.ArchiveFolder == "" {
		if onlyDue {
			return nil
		}
		return errors.New("configure an archive folder first")
	}
	if onlyDue && cfg.ArchiveNextRun > now.Unix() {
		return nil
	}
	if err := r.prepareIndex(); err != nil {
		return err
	}
	if r.index == nil || !validArchiveDays(cfg.ArchiveDays) {
		return errors.New("invalid archive configuration")
	}
	ctx, cancel := context.WithCancel(caller)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	r.event("info", "Checking local blob residence for archive")
	next := now.Unix() + secondsPerDay
	err := r.archiveFiles(ctx, cfg, now.Unix(), &next)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	current := r.cfg
	if cfg.ArchiveFolder != current.ArchiveFolder || cfg.ArchiveDays != current.ArchiveDays {
		return errors.New("archive settings changed during the scan")
	}
	current.ArchiveNextRun = next
	if err == nil {
		current.ArchiveLastRun = now.Unix()
	} else {
		r.event("warning", "Archive will retry · "+err.Error())
	}
	return errors.Join(err, r.saveCfg(current))
}

func (r *Repo) archiveEntries() (map[string][]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conflict != "" {
		return nil, errors.New("resolve the Git conflict before archiving")
	}
	entries := map[string][]byte{}
	err := r.db.Walk("HEAD", nil, func(p string, _ gitdb.ObjectID, read func() ([]byte, error)) error {
		if _, draft := r.drafts[p]; draft {
			return nil
		}
		if !safePath(p) {
			return fmt.Errorf("invalid repository path %q", p)
		}
		b, e := read()
		if e != nil {
			return e
		}
		_, blob, e := r.parseNode(p, b)
		if blob {
			entries[p] = b
		}
		return e
	})
	return entries, err
}

func (r *Repo) archiveFiles(ctx context.Context, cfg Config, now int64, next *int64) (result error) {
	entries, err := r.archiveEntries()
	if err != nil {
		return err
	}
	src, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer src.Close()
	archive, err := r.archiveDirectory(cfg.ArchiveFolder, false)
	if err != nil {
		return err
	}
	defer archive.Close()
	paths := slices.Collect(maps.Keys(entries))
	slices.Sort(paths)
	cutoff := now - int64(cfg.ArchiveDays)*secondsPerDay
	verified := make(map[string]archiveCopy)
	var firstErr error
	total := 0
	// Reconcile once even if cancellation leaves earlier batches committed.
	defer func() {
		if total == 0 || r.network == nil || r.ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		head, _ := r.Heads()
		if r.target != head {
			result = errors.Join(result, r.planPendingLocked())
		}
	}()
	lastBatch := time.Now()
	commitBatch := func() error {
		count, err := r.commitArchive(ctx, cfg, cutoff, verified)
		total += count
		clear(verified)
		lastBatch = time.Now()
		return err
	}
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, _, err := r.parseNode(p, entries[p])
		if err == nil {
			var since int64
			since, err = r.archiveResidence(ctx, src, p, n)
			if err == nil && since > 0 && since <= cutoff {
				var copy archiveCopy
				copy, err = r.copyToArchive(ctx, src, archive, p, n)
				if err == nil {
					verified[p] = copy
				}
			} else if err == nil && since > cutoff && since < cutoff+(*next-now) {
				*next = now + (since - cutoff)
			}
		}
		if err != nil {
			r.event("warning", fmt.Sprintf("Kept %s · %v", p, err))
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", p, err)
			}
		}
		// A scheduled job has a finite runtime. Completed batches leave the
		// next invocation fewer Git nodes to visit even after an interruption.
		if len(verified) >= archiveBatchSize || len(verified) > 0 && time.Since(lastBatch) >= 15*time.Second {
			if err := commitBatch(); err != nil {
				return errors.Join(firstErr, err)
			}
		}
	}
	err = commitBatch()
	r.event("result", fmt.Sprintf("Archive checked %d blobs · %d removals committed", len(paths), total))
	return errors.Join(firstErr, err)
}

func (r *Repo) archiveResidence(ctx context.Context, src *os.Root, p string, n Node) (int64, error) {
	if since := r.index.residentSince(p, n); since != 0 {
		return since, nil
	}
	// Older locators can lack a receipt date. Serialize first verification
	// with checkout and GC so an obsolete node cannot replace a new locator.
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	if _, err := r.verifyArchiveSource(ctx, src, p, n, io.Discard); err != nil {
		return 0, err
	}
	if err := r.indexVisible(src, p, n); err != nil {
		return 0, err
	}
	return r.index.residentSince(p, n), nil
}

// Recheck only verified candidates against the current tree. Concurrent owner
// edits, downloads and peer commits can all run while the bytes are copied.
func (r *Repo) commitArchive(ctx context.Context, cfg Config, cutoff int64, verified map[string]archiveCopy) (int, error) {
	if len(verified) == 0 {
		return 0, nil
	}
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	src, err := os.OpenRoot(r.Folder)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	dst, err := r.archiveDirectory(cfg.ArchiveFolder, false)
	if err != nil {
		return 0, err
	}
	defer dst.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cfg.ArchiveFolder != cfg.ArchiveFolder || r.cfg.ArchiveDays != cfg.ArchiveDays || r.conflict != "" {
		return 0, errors.New("archive policy or Git conflict changed during verification")
	}
	head, err := r.db.Ref("HEAD")
	if err != nil || head == "" {
		return 0, err
	}
	entries, err := r.db.SelectedAt(head, slices.Collect(maps.Keys(verified)))
	if err != nil {
		return 0, err
	}
	changes := make(map[string]*[]byte)
	retired := make(map[string]string)
	var skipped error
	for p, copy := range verified {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if _, draft := r.drafts[p]; draft || !r.sameNode(p, entries[p], copy.node) {
			r.event("warning", "Kept changed registry entry · "+p)
			continue
		}
		since := r.index.residentSince(p, copy.node)
		if since == 0 || since > cutoff || !stillArchiveFile(src, p, copy.source) {
			r.event("warning", "Kept changed source · "+p)
			continue
		}
		dir, err := archiveSubdir(dst, filepath.Dir(p), false)
		if err == nil {
			if !stillArchiveFile(dir, filepath.Base(p), copy.destination) {
				err = errors.New("archive copy changed after verification")
			}
			dir.Close()
		}
		if err != nil {
			skipped = fmt.Errorf("%s: %w", p, err)
			r.event("warning", "Kept "+skipped.Error())
			continue
		}
		changes[p] = nil
		retired[p] = copy.node.SHA256
	}
	if len(changes) == 0 {
		return 0, skipped
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := r.rememberRetired(retired); err != nil {
		return 0, err
	}
	if err := r.db.CommitFrom(head, changes, r.Config().Device, "Archive verified blobs"); err != nil {
		return 0, err
	}
	head, err = r.db.Ref("HEAD")
	if err != nil {
		return len(changes), err
	}
	r.registryHead.Store(&head)
	r.revision.Add(1)
	for p, hash := range retired {
		r.event("detail", fmt.Sprintf("Verified archive copy · %s · SHA-256 %s · Git removal %.8s", filepath.Join(cfg.ArchiveFolder, p), hash, head))
	}
	r.event("detail", fmt.Sprintf("Archived %d blobs · %.8s", len(changes), head))
	// Cold maintenance opens read/write local state only. The next foreground
	// open reconciles this commit through the usual planning and checkout path.
	if r.network != nil && r.running > 0 {
		err = r.planLocked()
	}
	return len(changes), errors.Join(skipped, err)
}
