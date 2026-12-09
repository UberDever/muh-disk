package replica

import (
	"errors"
	"fmt"
	"os"
	"path"
)

// RemoveTracked checks the entire selection, saves the Git review and erases
// the matching local files. A restart can finish any remaining deletions.
func (r *Repo) RemoveTracked(paths []string) error {
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	s, err := r.snapshot()
	if err != nil {
		return err
	}
	files := make(map[string]string, len(paths))
	for _, p := range paths {
		id, err := diskID(root, p)
		if err != nil {
			return err
		}
		state, err := s.state(p, id)
		if err != nil {
			return err
		}
		if state != Present {
			return fmt.Errorf("cannot remove %s: %s", p, state)
		}
		files[p] = id
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	head, err := r.db.Ref("HEAD")
	if err != nil {
		return err
	}
	if head != s.head {
		return errors.New("HEAD changed. Review the folder again")
	}
	if err := r.updateDrafts(func(m map[string]Draft) error {
		for p, id := range files {
			m[p] = Draft{Staged: true, Remove: true, Base: entryID(s.entries, p), Erase: id}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, p := range paths {
		r.event("info", "Staged Git removal · "+p)
		if j := r.jobs[p]; j != nil {
			if j.cancel != nil {
				j.cancel()
			}
			delete(r.jobs, p)
		}
	}
	return r.finishPendingRemovals(root, s.entries)
}

func (r *Repo) resumeFileRemovals() error {
	for _, d := range r.drafts {
		if d.Erase == "" {
			continue
		}
		if err := r.prepareIndex(); err != nil {
			return err
		}
		root, err := os.OpenRoot(r.Folder)
		if err != nil {
			return err
		}
		defer root.Close()
		entries, err := r.db.Entries("HEAD")
		if err != nil {
			return err
		}
		return r.finishPendingRemovals(root, entries)
	}
	return nil
}

// Called before startup workers begin, or with treeMu and mu held.
func (r *Repo) finishPendingRemovals(root *os.Root, entries map[string][]byte) error {
	var finished []string
	for p, d := range r.drafts {
		if !d.Staged || !d.Remove || d.Erase == "" {
			continue
		}
		if !safePath(p) {
			return fmt.Errorf("invalid removal path %q", p)
		}
		if entryID(entries, p) != d.Base {
			r.event("waiting", "Git entry changed before local removal · "+p)
		} else {
			if err := r.index.forgetResidence(p, d.Erase); err != nil {
				return err
			}
			info, err := removeVerified(root, p, d.Erase)
			switch {
			case os.IsNotExist(err):
				r.event("detail", "Local file already absent · "+p)
				pruneEmptyParents(root, path.Dir(p))
			case err != nil:
				return fmt.Errorf("remove local file %s: %w", p, err)
			case info == nil:
				r.event("waiting", "Kept changed local file · "+p)
			default:
				r.event("done", fmt.Sprintf("Removed local file · %s · %d bytes · SHA-256 %s", p, info.Size(), d.Erase))
				pruneEmptyParents(root, path.Dir(p))
			}
		}
		finished = append(finished, p)
	}
	if len(finished) == 0 {
		return nil
	}
	return r.updateDrafts(func(m map[string]Draft) error {
		for _, p := range finished {
			d := m[p]
			d.Erase = ""
			m[p] = d
		}
		return nil
	})
}
