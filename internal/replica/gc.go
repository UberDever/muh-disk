package replica

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

type gcCounts struct {
	files, blocks, temps int
	bytes                int64
}

// CollectGarbage is a manual operation on this replica. A busy or incomplete
// sync permits only cleanup of abandoned sibling temporary files.
func (r *Repo) CollectGarbage() (err error) {
	var counts gcCounts
	var waiting string
	defer func() {
		msg := fmt.Sprintf("Garbage collection · removed %d blob files, %d cache blocks, %d temporary files (%d bytes)", counts.files, counts.blocks, counts.temps, counts.bytes)
		level := "result"
		if err != nil {
			level, msg = "error", msg+" · "+err.Error()
		} else if waiting != "" {
			level, msg = "warning", msg+" · "+waiting
		}
		r.event(level, msg)
	}()
	var work *os.Root
	if r.Folder != "" {
		work, err = os.OpenRoot(r.Folder)
		if err != nil {
			return err
		}
		defer work.Close()
		if err = collectSiblingTemps(work, &counts); err != nil {
			return err
		}
	}
	if !r.session.TryLock() {
		waiting = "Kept completed blobs while sync is active"
		return nil
	}
	defer r.session.Unlock()
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.activity.TryLock() {
		waiting = "Kept completed blobs while a peer request or transfer is active"
		return nil
	}
	defer r.activity.Unlock()
	for _, job := range r.jobs {
		if job.State == "Queued" || job.State == "Receiving" {
			waiting = "Kept completed blobs while a transfer is active"
			return nil
		}
	}
	head, err := r.db.Ref("HEAD")
	if err != nil {
		return err
	}
	old, err := r.db.Ref(gitdb.Checkpoint)
	if err != nil {
		return err
	}
	if old != head || r.conflict != "" {
		waiting = "Kept completed blobs until sync finishes"
		return nil
	}
	entries, err := r.db.Entries("HEAD")
	if err != nil {
		return err
	}
	private, err := os.OpenRoot(r.Root)
	if err != nil {
		return err
	}
	defer private.Close()
	var baseline map[string]string
	if work != nil {
		baseline, err = r.checkoutBaseline()
		if err != nil {
			return err
		}
	}
	caches, err := openGCCaches(private, work)
	if err != nil {
		return err
	}
	defer closeGCCaches(caches)
	live, err := r.gcReachable(work, caches, entries, baseline)
	if err != nil {
		return err
	}
	if work != nil {
		r.protectChunkSources(work, caches, baseline, live)
		if err := r.collectRetired(work, baseline, live, &counts); err != nil {
			return err
		}
	}
	return sweepGCCaches(caches, live, &counts)
}

func (r *Repo) collectRetired(root *os.Root, baseline map[string]string, live gcReachable, counts *gcCounts) error {
	changed := false
	for p, value := range baseline {
		hash, retired := strings.CutPrefix(value, retiredPrefix)
		if !retired || live.paths[p] || live.files[hash] {
			continue
		}
		_, blob := r.FileType(p)
		if !blob {
			// Overflow paths cannot be identified by their extension alone.
			r.index.mu.RLock()
			f := r.index.paths[p]
			blob = f != nil && f.Hash == hash
			r.index.mu.RUnlock()
		}
		if !workFolderPath(p) || !blob || !gcFileName(hash) {
			return fmt.Errorf("invalid retired blob %q", p)
		}
		// Invalidate the receipt date durably before unlink. If the process
		// stops here, a future copy cannot inherit a collected blob's age.
		if err := r.index.forgetResidence(p, hash); err != nil {
			return err
		}
		st, err := removeVerified(root, p, hash)
		missing := os.IsNotExist(err)
		if err != nil && !missing {
			return err
		}
		if st != nil || missing {
			if st != nil {
				counts.files++
				counts.bytes += st.Size()
				r.event("detail", fmt.Sprintf("Collected retired blob · %s · %d bytes · SHA-256 %s", p, st.Size(), hash))
				pruneEmptyParents(root, path.Dir(p))
			}
			if err := r.index.forget(p, hash); err != nil {
				return err
			}
		} else {
			r.event("detail", "Kept changed local file during garbage collection · "+p)
		}
		delete(baseline, p)
		changed = true
	}
	if changed {
		if err := writeJSON(filepath.Join(r.Root, "checkout.json"), baseline); err != nil {
			return err
		}
		r.revision.Add(1)
	}
	return nil
}
