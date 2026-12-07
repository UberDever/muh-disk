package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"

	"strings"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
	"golang.org/x/sys/unix"
)

// A working, staged or committed pointer reserves the logical payload name even
// when that payload has never been downloaded or the working pointer is missing.
type scheduleNames struct {
	git, blobs, deleted *gitstore.PathSet
}

func readScheduleNames(root string, planned map[string][]byte) (scheduleNames, error) {
	known, err := gitstore.KnownPaths(root)
	if err != nil {
		return scheduleNames{}, err
	}
	names := scheduleNames{known, known.EmptyCopy(), known.EmptyCopy()}
	for _, dir := range []string{pointers, tombstones} {
		add := func(name string, raw []byte) error {
			logical, err := logicalRecord(dir, name, raw)
			if err != nil {
				return err
			}
			if dir == pointers {
				var owner string
				if bytes.Equal(planned[name], raw) {
					owner = name
				}
				names.blobs.Reserve(logical, owner)
			} else {
				names.deleted.Add(logical)
			}
			return nil
		}
		if err := eachRecord(root, dir, add); err != nil {
			return names, err
		}
		for _, read := range []func(string, string) (map[string][]byte, error){gitstore.FilesAtHead, gitstore.FilesAtIndex} {
			records, err := read(root, dir)
			if err != nil {
				return names, err
			}
			for name, raw := range records {
				if err := add(name, raw); err != nil {
					return names, err
				}
			}
		}
	}
	return names, nil
}

func logicalRecord(dir, name string, raw []byte) (string, error) {
	if dir == pointers {
		b, err := pointerRecord(name, raw)
		return b.Path, err
	}
	fields, err := decode(raw, 'd', 1)
	if err != nil {
		return "", err
	}
	p := fields[0]
	if !safePath(p) || key(p) != name {
		return "", errors.New("invalid scheduled registry path")
	}
	return p, nil
}

// ScheduledFilter protects a user-visible path even when Git sees only a
// hashed registry pointer. Normal Git file/index conflicts are checked by checkout.
func ScheduledFilter(ctx context.Context, root string) (gitstore.AdditionFilter, error) {
	names, err := readScheduleNames(root, nil)
	if err != nil {
		return nil, err
	}
	disputed := func(p string) (bool, error) {
		return false, fmt.Errorf("%w: peer change overlaps local files at %q", gitstore.ErrNeedsReview, p)
	}
	return func(p string, raw []byte) (bool, error) {
		if strings.HasPrefix(p, pointers+"/") {
			b, err := pointerRecord(strings.TrimPrefix(p, pointers+"/"), raw)
			logical := b.Path
			if err != nil {
				return false, err
			}
			if names.git.Has(logical) {
				return false, &gitstore.CatalogReplacement{Record: logical, Path: logical}
			}
			if names.git.Overlaps(logical) {
				return disputed(logical)
			}
			if names.blobs.Has(logical) {
				return true, nil
			}
			if names.blobs.Overlaps(logical) {
				return disputed(logical)
			}
			// This pointer would claim locally created bytes or a directory of user
			// files that Git cannot see behind its separate registry representation.
			d, err := openDir(root, path.Dir(logical), false)
			if errors.Is(err, os.ErrNotExist) {
				return true, nil
			}
			if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
				return disputed(logical)
			}
			if err != nil {
				return false, err
			}
			defer d.Close()
			var st unix.Stat_t
			err = unix.Fstatat(int(d.Fd()), path.Base(logical), &st, unix.AT_SYMLINK_NOFOLLOW)
			if errors.Is(err, os.ErrNotExist) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			if st.Mode&unix.S_IFMT != unix.S_IFREG {
				return disputed(logical)
			}
			if st.Size != b.Size {
				return disputed(logical)
			}
			f, err := openRegular(d, path.Base(logical))
			if err != nil {
				return false, err
			}
			defer f.Close()
			cid, err := content.Hash(ctx, f)
			if err != nil {
				return false, err
			}
			if cid == b.CID {
				return true, nil
			}
			return disputed(logical)
		}
		if strings.HasPrefix(p, ".muh-disk/") {
			return true, nil
		}
		if names.blobs.Has(p) {
			return false, &gitstore.CatalogReplacement{Record: path.Join(pointers, key(p)), Path: p}
		}
		if names.blobs.Overlaps(p) {
			return disputed(p)
		}
		return true, nil
	}, nil
}

const additionsJournal = ".git/muh-disk-native/catalog/pending-additions.json"

// Embedding the old entry keeps pending-additions arrays from previous releases readable.
type scheduledAddition struct {
	gitstore.Addition
	Origin *originState `json:",omitempty"`
}

func (a scheduledAddition) pointer() (Blob, error) {
	name, ok := strings.CutPrefix(a.Path, pointers+"/")
	if !ok {
		return Blob{}, errors.New("invalid pending blob pointer")
	}
	fields, err := decode(a.Record, 'b', 3)
	if err != nil {
		return Blob{}, err
	}
	b, err := checkedPointer(name, fields)
	if err != nil {
		return Blob{}, err
	}
	if strconv.FormatInt(b.Size, 10) != fields[2] {
		return Blob{}, nil
	} // Only generated decimal size spellings were eligible on older releases.
	if a.Origin != nil && (a.Origin.Blob != b || a.Origin.StagedAt.IsZero()) {
		return Blob{}, errors.New("invalid pending source identity")
	}
	return b, nil
}

func readAdditions(root string) ([]scheduledAddition, error) {
	var plan []scheduledAddition
	err := readPrivateJSON(root, additionsJournal, &plan)
	return plan, err
}

// PendingStages keeps a shared CAR alive while a scheduled pointer is waiting
// for Git, including older journals whose source may already have expired.
func PendingStages(root string) (map[string]bool, error) {
	plan, err := readAdditions(root)
	protected := map[string]bool{}
	if errors.Is(err, os.ErrNotExist) {
		return protected, nil
	}
	if err != nil {
		return nil, err
	}
	for _, a := range plan {
		if len(a.Record) == 0 {
			continue
		}
		b, err := a.pointer()
		if err != nil {
			return nil, err
		}
		if b.Path != "" {
			protected[b.CID] = true
		}
	}
	return protected, nil
}

// A pre-fix process could finish TTL expiry after persisting the journal but
// before committing its pointer. Only that exact recorded removal and verified
// private archive can substitute for a missing original.
func recoverExpired(ctx context.Context, root string, n *content.Node, b Blob) (bool, error) {
	old, err := readOrigin(root, b)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || old.ExpiredAt.IsZero() || old.Pulled || old.Original.Ino == 0 {
		return false, err
	}
	matched, err := baselineMatches(root, b)
	if err != nil || !matched {
		return false, err
	}
	if err := n.VerifyStage(ctx, b.CID); err != nil {
		return false, err
	}
	return true, nil
}

func scheduledSource(ctx context.Context, root string, n *content.Node, b Blob, origin *originState) (fileID, bool, error) {
	d, err := openDir(root, path.Dir(b.Path), false)
	var f *os.File
	if err == nil {
		defer d.Close()
		f, err = openRegular(d, path.Base(b.Path))
	}
	if errors.Is(err, os.ErrNotExist) {
		ok, e := recoverExpired(ctx, root, n, b)
		return fileID{}, ok, e
	}
	if sourceCollision(err) {
		return fileID{}, false, nil
	}
	if err != nil {
		return fileID{}, false, err
	}
	defer f.Close()
	before, err := identify(f)
	if err != nil || before.Size != b.Size {
		return fileID{}, false, err
	}
	// A live pending source might share its CAR with an older released path.
	// Rebuild a missing archive before committing a new custody obligation.
	has := false
	if origin != nil {
		has, err = n.HasStage(b.CID)
		if err != nil {
			return fileID{}, false, err
		}
	}
	if origin == nil || before != origin.Original {
		cid, err := content.Hash(ctx, f)
		if err != nil || cid != b.CID {
			return fileID{}, false, err
		}
		if origin != nil && !has {
			_, err = f.Seek(0, 0)
			if err != nil {
				return fileID{}, false, err
			}
		}
	}
	if origin != nil && !has {
		err = n.StageExpected(ctx, b.CID, f)
	}
	if err == nil {
		err = unchanged(f, d, path.Base(b.Path), before)
	}
	return before, err == nil, err
}

func sourceStat(root, p string) (fileID, error) {
	d, err := openDir(root, path.Dir(p), false)
	if err != nil {
		return fileID{}, err
	}
	defer d.Close()
	return statRegularAt(d, path.Base(p))
}

func sourceCollision(err error) bool {
	return errors.Is(err, errNotRegular) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP)
}

type scheduledPointer struct {
	blob     Blob
	origin   *originState
	verified fileID
}

func resumeAdditions(ctx context.Context, root string, n *content.Node, pending []scheduledAddition, deferred *gitstore.PathSet) error {
	plan := make([]gitstore.Addition, 0, len(pending))
	records := map[string][]byte{}
	sources := map[string]*scheduledPointer{}
	for _, a := range pending {
		if len(a.Record) == 0 {
			plan = append(plan, a.Addition)
			continue
		}
		b, err := a.pointer()
		if err != nil {
			return err
		}
		if b.Path == "" {
			continue
		}
		records[path.Base(a.Path)] = a.Record
		sources[a.Path] = &scheduledPointer{blob: b, origin: a.Origin}
		plan = append(plan, a.Addition)
	}
	prepare := func(a gitstore.Addition) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		source := sources[a.Path]
		if source == nil {
			if !safePath(a.Path) || deferred.Overlaps(a.Path) {
				return false, nil
			}
			_, err := sourceStat(root, a.Path)
			if sourceCollision(err) || errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return err == nil, err
		}
		if deferred.Overlaps(source.blob.Path) {
			return false, nil
		}
		id, ok, err := scheduledSource(ctx, root, n, source.blob, source.origin)
		source.verified = id
		return ok, err
	}
	var names scheduleNames
	reserve := func(a gitstore.Addition) (bool, error) {
		if names.git == nil {
			var err error
			names, err = readScheduleNames(root, records)
			if err != nil {
				return false, err
			}
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		source := sources[a.Path]
		if source == nil {
			if names.deleted.Overlaps(a.Path) || names.blobs.Overlaps(a.Path) {
				return false, nil
			}
			names.git.Add(a.Path)
			return true, nil
		}
		name := path.Base(a.Path)
		b := source.blob
		if names.git.Overlaps(b.Path) || names.deleted.Overlaps(b.Path) || names.blobs.OverlapsExcept(b.Path, name) {
			return false, nil
		}
		// The data hash was computed before locking. Recheck the source name/identity
		// against that sample before accepting its pointer in the latest Git index.
		id := source.verified
		current, err := sourceStat(root, b.Path)
		if errors.Is(err, os.ErrNotExist) {
			if id != (fileID{}) {
				return false, nil
			}
		} else if sourceCollision(err) {
			return false, nil
		} else if err != nil || current != id {
			return false, err
		}
		names.blobs.Reserve(b.Path, name)
		return true, nil
	}
	if err := gitstore.FinishReservedAdditions(root, plan, prepare, reserve); err != nil {
		return err
	}
	return gitstore.WithIndexLock(root, func() error {
		if err := inspectScheduledStages(root, pending, finishScheduledPointer); err != nil {
			return err
		}
		return removeRecord(root, additionsJournal)
	})
}

func finishScheduledPointer(root string, a scheduledAddition, b Blob) error {
	err := createRecord(root, a.Path, a.Record)
	if errors.Is(err, os.ErrExist) {
		var raw []byte
		raw, err = readRecord(root, a.Path)
		if err == nil && !bytes.Equal(raw, a.Record) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if err = remember(root, b); err != nil {
		return err
	}
	if a.Origin != nil {
		return saveNewOrigin(root, *a.Origin)
	}
	return nil
}

// An interrupted index write can leave a pointer or a competing ordinary
// stage without the matching branch update. Preserve both the Git stage and
// the private custody intent until the user resolves that path.
func inspectScheduledStages(root string, pending []scheduledAddition, finish func(string, scheduledAddition, Blob) error) error {
	plan := make([]gitstore.Addition, 0, len(pending))
	for _, a := range pending {
		plan = append(plan, a.Addition)
	}
	states, err := gitstore.AdditionStates(root, plan)
	if err != nil {
		return err
	}
	var names scheduleNames
	var conflict error
	for _, a := range pending {
		state := states[a.Path]
		if !state.Staged {
			continue
		}
		logical := a.Path
		if len(a.Record) > 0 {
			b, err := a.pointer()
			if err != nil {
				return err
			}
			if b.Path == "" {
				continue
			}
			logical = b.Path
			if state.Committed && finish != nil {
				if err := finish(root, a, b); err != nil {
					return err
				}
			}
		} else if !state.Committed {
			if names.git == nil {
				names, err = readScheduleNames(root, nil)
				if err != nil {
					return err
				}
			}
			if !names.blobs.Overlaps(logical) && !names.deleted.Overlaps(logical) {
				continue
			}
		}
		if !state.Committed {
			conflict = fmt.Errorf("%w: scheduled entry for %q is still staged without its commit; reconcile its Git stage and retry scheduled sync", gitstore.ErrNeedsReview, logical)
		}
	}
	return conflict
}

func checkPendingStages(root string) error {
	pending, err := readAdditions(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return inspectScheduledStages(root, pending, nil)
}

// CommitReviewed publishes the approved index while retaining custody of
// generated stages belonging to an interrupted scheduled operation.
func CommitReviewed(root, message string) error {
	return gitstore.WithIndexLock(root, func() error {
		if err := checkPendingStages(root); err != nil {
			return err
		}
		return gitstore.Commit(root, message)
	})
}

// CommitAdditions records genuinely new regular files in a HEAD-based commit.
// A private, fsynced intent lets an interrupted index write finish on reopen.
func CommitAdditions(ctx context.Context, root string, n *content.Node, rules Rules, applied map[string]string) error {
	names, err := readScheduleNames(root, nil)
	if err != nil {
		return err
	}
	deferred := names.git.EmptyCopy()
	for peer, tip := range applied {
		err := gitstore.VisitDeferredPaths(root, peer, tip, func(p string, raw []byte) error {
			if len(raw) > 0 {
				logical, err := logicalRecord(path.Dir(p), path.Base(p), raw)
				if err != nil {
					return err
				}
				deferred.Add(logical)
			} else if safePath(p) {
				deferred.Add(p)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	pending, err := readAdditions(root)
	if err == nil {
		if err := resumeAdditions(ctx, root, n, pending, deferred); err != nil {
			return err
		}
		names, err = readScheduleNames(root, nil)
		if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cs := changeSet{write: map[string][]byte{}}
	err = gitstore.WithIgnoreCheck(root, func(isIgnored func(string) (bool, error)) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			if rel == "." {
				return nil
			}
			if !safePath(rel) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
					return filepath.SkipDir
				} else if !errors.Is(err, os.ErrNotExist) {
					return err
				}
				ignored, err := isIgnored(rel)
				if err != nil {
					return err
				}
				if ignored {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if deferred.Overlaps(rel) || names.git.Overlaps(rel) || names.blobs.Overlaps(rel) || names.deleted.Overlaps(rel) {
				return nil
			}
			ignored, err := isIgnored(rel)
			if err != nil || ignored {
				return err
			}
			return cs.record(ctx, root, rel, inventory{}, n, rules, &hashCache{})
		})
	})
	if err != nil {
		return err
	}
	if len(cs.stage) == 0 {
		return nil
	}
	slices.Sort(cs.stage)
	plan, err := gitstore.PlanAdditions(root, cs.stage, cs.write)
	if err != nil || len(plan) == 0 {
		return err
	}
	origins := make(map[string]*originState, len(cs.origins))
	for i := range cs.origins {
		o := &cs.origins[i]
		origins[path.Join(pointers, key(o.Path))] = o
	}
	pending = make([]scheduledAddition, 0, len(plan))
	for _, a := range plan {
		pending = append(pending, scheduledAddition{a, origins[a.Path]})
	}
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	if err := createRecord(root, additionsJournal, data); err != nil {
		return fmt.Errorf("save pending additions: %w", err)
	}
	return resumeAdditions(ctx, root, n, pending, deferred)
}
