package replica

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

type observation struct {
	Hash string
	Size int64
}

func observe(root *os.Root, path string) (observation, error) {
	file, err := openRegular(root, path)
	if os.IsNotExist(err) {
		return observation{}, nil
	}
	if err != nil {
		return observation{}, err
	}
	defer file.Close()
	hash, size, err := fileDigest(file)
	return observation{hash, size}, err
}

type choice struct {
	Action, Base, State string
	Observed            observation
	Draft               Draft
}

func sameDraft(a, b Draft) bool {
	return a.Submitted == b.Submitted && a.Base == b.Base && a.Staged == b.Staged && a.Remove == b.Remove && a.Erase == b.Erase && bytes.Equal(a.Data, b.Data)
}

func (s treeSnapshot) reviewFile(path, id string) (WorkFile, error) {
	state, err := s.state(path, id)
	f := WorkFile{Path: path, State: state, HasStage: s.drafts[path].Staged}
	if err != nil {
		return f, err
	}
	if _, tracked := s.entries[path]; tracked && state == Unstaged {
		f.State = "Changed"
	}
	if c, ok := s.choices[path]; ok {
		f.Pending = c.Action
		switch c.Action {
		case "Stage":
			if c.State == "Changed" {
				f.State = "Changed staged"
			} else {
				f.State = Staged
			}
		case "Remove":
			f.State = "Removal selected"
		case "Discard":
			f.State = "Discard selected"
		default:
			f.State = c.Action + " selected"
		}
	}
	return f, nil
}

func (f WorkFile) ReviewActions() []string {
	if f.Pending == "Remove" {
		return []string{"Restore", "Unstage"}
	}
	if f.Pending != "" {
		return []string{"Unstage"}
	}
	if f.HasStage {
		if f.State == Removed {
			return []string{"Restore"}
		}
		return []string{"Unstage"}
	}
	switch f.State {
	case Unstaged, PendingGC:
		return []string{"Stage"}
	case "Changed":
		return []string{"Stage", "Discard"}
	case Present, Waiting, Removed:
		return []string{"Remove"}
	}
	return nil
}

// SelectFiles records one batch in RAM. A later selection error leaves the batch unchanged.
func (r *Repo) SelectFiles(paths []string, action string) error {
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
	next := maps.Clone(r.choices)
	if next == nil {
		next = map[string]choice{}
	}
	for _, p := range paths {
		if c, ok := next[p]; ok {
			if action != "Unstage" && !(action == "Restore" && c.Action == "Remove") {
				return fmt.Errorf("cancel the selection for %s first", p)
			}
			delete(next, p)
			continue
		}
		c, err := s.choose(root, p, action)
		if err != nil {
			return err
		}
		next[p] = c
	}
	r.setChoices(next)
	return nil
}

func (s treeSnapshot) choose(root *os.Root, p, action string) (choice, error) {
	o, err := observe(root, p)
	if err != nil {
		return choice{}, err
	}
	f, err := s.reviewFile(p, o.Hash)
	if err != nil {
		return choice{}, err
	}
	if !slices.Contains(f.ReviewActions(), action) || (action == "Stage" && o.Hash == "") {
		return choice{}, fmt.Errorf("%s unavailable for %s (%s)", action, p, f.State)
	}
	return choice{action, entryID(s.entries, p), f.State, o, s.drafts[p]}, nil
}

func (r *Repo) setChoices(next map[string]choice) {
	r.choices = next
	r.selectedCount.Store(int64(len(next)))
	r.revision.Add(1)
}
func (r *Repo) SelectionCount() int { return int(r.selectedCount.Load()) }
func (r *Repo) ClearSelection() error {
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	r.setChoices(nil)
	return nil
}

func (r *Repo) SelectAll() error {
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
	s.choices = nil
	next := map[string]choice{}
	dirs := []string{""}
	for len(dirs) > 0 {
		dir := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		rows, err := s.browse(root, dir)
		if err != nil {
			return err
		}
		for _, f := range rows {
			if f.Directory {
				dirs = append(dirs, f.Path)
				continue
			}
			if f.HasStage {
				continue
			}
			action := "Stage"
			switch f.State {
			case Removed:
				action = "Remove"
			case Unstaged, "Changed":
			default:
				continue
			}
			c, err := s.choose(root, f.Path, action)
			if err != nil {
				return err
			}
			next[f.Path] = c
		}
	}
	r.setChoices(next)
	return nil
}

// Validate every observation, including Git entries, before changing files or review.json.
func (r *Repo) SubmitSelection() error {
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
	paths := slices.Sorted(maps.Keys(r.choices))
	if len(paths) == 0 {
		return nil
	}
	next := map[string]Draft{}
	replacements := map[string]*preparedEntry{}
	for _, p := range paths {
		c := r.choices[p]
		if err := c.validateFile(root, p); err != nil {
			return err
		}
		if entryID(s.entries, p) != c.Base || !sameDraft(s.drafts[p], c.Draft) {
			return fmt.Errorf("%s: Git entry changed since selection", p)
		}
	}
	for _, p := range paths {
		c := r.choices[p]
		o := c.Observed
		switch c.Action {
		case "Stage":
			b, err := r.capture(root, p)
			if err != nil {
				return err
			}
			hash, err := r.contentID(p, b)
			if err != nil {
				return err
			}
			if hash != o.Hash {
				return fmt.Errorf("%s changed during Submit", p)
			}
			next[p] = Draft{Data: b, Submitted: true, Staged: true, Base: c.Base}
		case "Remove":
			next[p] = Draft{Remove: true, Staged: true, Base: c.Base, Erase: o.Hash}
		case "Unstage":
		case "Restore", "Discard":
			if c.Action == "Restore" && o.Hash != "" {
				continue
			}
			var peers []Peer
			if c.Action == "Discard" {
				peers = r.Config().Peers
			}
			entry, err := r.prepareEntry(root, p, s.entries[p], peers)
			if err != nil {
				if c.Action == "Restore" && errors.Is(err, errMissingBlock) {
					continue
				}
				return fmt.Errorf("%s: %w", p, err)
			}
			defer entry.tmp.close()
			replacements[p] = entry
		default:
			return fmt.Errorf("unsupported action %q", c.Action)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	head, err := r.db.Ref("HEAD")
	if err != nil {
		return err
	}
	if head != s.head {
		return errors.New("HEAD changed during Submit")
	}
	for _, p := range paths {
		c := r.choices[p]
		if !sameDraft(r.drafts[p], c.Draft) {
			return fmt.Errorf("%s: submitted entry changed", p)
		}
		if len(replacements) > 0 {
			if err := c.validateFile(root, p); err != nil {
				return err
			}
		}
	}
	for _, p := range paths {
		c := r.choices[p]
		if entry := replacements[p]; entry != nil {
			if err := entry.install(r, root, p, c.Observed.Hash); err != nil {
				return err
			}
		} else if c.Action == "Restore" && c.Observed.Hash == "" {
			if err := r.invalidateCheckoutLocked(head); err != nil {
				return err
			}
			delete(s.previous, p)
			if err := writeJSON(filepath.Join(r.Root, "checkout.json"), s.previous); err != nil {
				return err
			}
		}
	}
	if err := r.updateDrafts(func(m map[string]Draft) error {
		for _, p := range paths {
			delete(m, p)
		}
		maps.Copy(m, next)
		return nil
	}); err != nil {
		return err
	}
	r.setChoices(nil)
	for _, p := range paths {
		if next[p].Remove {
			if j := r.jobs[p]; j != nil {
				if j.cancel != nil {
					j.cancel()
				}
				delete(r.jobs, p)
			}
		}
	}
	if err := r.finishPendingRemovals(root, s.entries); err != nil {
		return err
	}
	r.requestCheckout()
	r.event("result", fmt.Sprintf("Submitted %d file choices", len(paths)))
	return nil
}
func (o observation) String() string {
	if o.Hash == "" {
		return "absent"
	}
	return fmt.Sprintf("%d bytes, SHA-256 %s", o.Size, o.Hash)
}

func (c choice) validateFile(root *os.Root, p string) error {
	o, err := observe(root, p)
	if err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	if o != c.Observed {
		return fmt.Errorf("%s changed since selection (was %s, now %s)", p, c.Observed, o)
	}
	return nil
}
