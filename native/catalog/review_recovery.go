package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"

	"github.com/UberDever/muh-disk/native/gitstore"
)

const reviewedJournal = ".git/muh-disk-native/catalog/pending-review.json"

type reviewedRecord struct {
	Working, Indexed, Target []byte
}

type reviewedIntent struct {
	Records map[string]reviewedRecord
	Seen    []Blob
	Origins []originState
}

func workingRecord(root, p string) ([]byte, error) {
	raw, err := readRecord(root, p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

func readPrivateJSON(root, rel string, into any) error {
	d, err := openDir(root, path.Dir(rel), false)
	if err != nil {
		return err
	}
	defer d.Close()
	f, err := openRegular(d, path.Base(rel))
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewDecoder(f).Decode(into)
}

// RecoverReviewed finishes the worktree side of a published index. A failure
// before Git's atomic index rename leaves the original working files intact.
func RecoverReviewed(root string) error {
	var j reviewedIntent
	if err := readPrivateJSON(root, reviewedJournal, &j); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return gitstore.WithIndexLock(root, func() error {
		index, err := gitstore.IndexRecords(root, slices.Collect(maps.Keys(j.Records)))
		if err != nil {
			return err
		}
		prior, next := true, true
		for p, r := range j.Records {
			prior = prior && bytes.Equal(index[p], r.Indexed)
			next = next && bytes.Equal(index[p], r.Target)
		}
		switch {
		case next:
			return j.finish(root)
		case prior:
			return removeRecord(root, reviewedJournal)
		default:
			return fmt.Errorf("Git index changed during an interrupted review; inspect the registry and %s", reviewedJournal)
		}
	})
}

func (j reviewedIntent) finish(root string) error {
	for p, r := range j.Records {
		if path.Dir(p) != pointers && path.Dir(p) != tombstones {
			return fmt.Errorf("invalid reviewed registry path %q", p)
		}
		for _, raw := range [][]byte{r.Working, r.Indexed, r.Target} {
			if raw != nil {
				if _, err := logicalRecord(path.Dir(p), path.Base(p), raw); err != nil {
					return err
				}
			}
		}
		raw, err := workingRecord(root, p)
		if err != nil {
			return err
		}
		if bytes.Equal(raw, r.Target) {
			continue
		}
		if !bytes.Equal(raw, r.Working) {
			return fmt.Errorf("registry file %q changed since review; preserve or reconcile it before retrying", p)
		}
		switch {
		case r.Target == nil:
			err = removeRecord(root, p)
		case raw == nil:
			err = createRecord(root, p, r.Target)
		default:
			err = putRecord(root, p, r.Target)
		}
		if err != nil {
			return err
		}
	}
	for _, b := range j.Seen {
		if !b.valid() {
			return errors.New("invalid reviewed blob")
		}
		if err := remember(root, b); err != nil {
			return err
		}
	}
	for _, state := range j.Origins {
		if !state.Blob.valid() || state.StagedAt.IsZero() {
			return errors.New("invalid reviewed origin")
		}
		if err := saveNewOrigin(root, state); err != nil {
			return err
		}
	}
	return removeRecord(root, reviewedJournal)
}

func (cs *changeSet) stageRegistry(root string, s inventory, checkIndex func() error) error {
	targets := make(map[string][]byte, len(cs.write)+len(cs.remove))
	for p, raw := range cs.write {
		targets[p] = raw
	}
	for _, p := range cs.remove {
		targets[p] = nil
	}
	j := reviewedIntent{Records: make(map[string]reviewedRecord, len(targets)), Seen: cs.seen, Origins: cs.origins}
	return gitstore.StageRecords(root, cs.stage, cs.untrack, targets, func(publish func() error) error {
		if err := checkIndex(); err != nil {
			return err
		}
		if err := checkPendingStages(root); err != nil {
			return err
		}
		index, err := gitstore.IndexRecords(root, slices.Collect(maps.Keys(targets)))
		if err != nil {
			return err
		}
		for p, target := range targets {
			raw, err := workingRecord(root, p)
			if err != nil {
				return err
			}
			if !bytes.Equal(raw, s.registry[p]) {
				return fmt.Errorf("registry file %q changed during review; retry", p)
			}
			j.Records[p] = reviewedRecord{Working: raw, Indexed: index[p], Target: target}
		}
		raw, err := json.Marshal(j)
		if err != nil {
			return err
		}
		if err := createRecord(root, reviewedJournal, raw); err != nil {
			return err
		}
		if err := publish(); err != nil {
			return err
		}
		return j.finish(root)
	})
}

type stagedDecisions struct{ head, index map[string][]byte }

// Read the two registry snapshots once for a restarted batch. Only decisions
// that no longer appear in the worktree review need this lookup.
func readStagedDecisions(root string, s inventory, deletes, restores []string) (stagedDecisions, error) {
	var paths []string
	add := func(p string) {
		name := key(p)
		paths = append(paths, path.Join(tombstones, name), path.Join(pointers, name))
	}
	for _, p := range deletes {
		if s.deleted[p] && !s.local[p] && !s.missing(p) {
			add(p)
		}
	}
	for _, p := range restores {
		if !s.deleted[p] && s.local[p] {
			add(p)
		}
	}
	var r stagedDecisions
	if len(paths) == 0 {
		return r, nil
	}
	var err error
	if r.index, err = gitstore.IndexRecords(root, paths); err == nil {
		r.head, err = gitstore.FilesAtHead(root, tombstones)
	}
	return r, err
}

// A worker may restart after staging and before its queue checkpoint. Keep
// its exact selection in the index, including later unstaged edits.
func (r stagedDecisions) contains(p string, s inventory, deleted bool) (bool, error) {
	if !safePath(p) || s.deleted[p] != deleted || s.local[p] == deleted {
		return false, nil
	}
	name := key(p)
	marker, ptr := path.Join(tombstones, name), path.Join(pointers, name)
	if (r.head[name] != nil) == deleted || (r.index[marker] != nil) != deleted {
		return false, nil
	}
	raw := r.head[name]
	if deleted {
		raw = r.index[marker]
	}
	logical, err := logicalRecord(tombstones, name, raw)
	if err != nil || logical != p {
		return false, err
	}
	if deleted {
		return r.index[ptr] == nil && !s.small[p], nil
	}
	return s.small[p] || (r.index[ptr] != nil && bytes.Equal(r.index[ptr], s.registry[ptr])), nil
}
