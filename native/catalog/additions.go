package catalog

import (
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

func readScheduleNames(root string) (scheduleNames, error) {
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
				names.blobs.Add(logical)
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
	var p string
	if dir == pointers {
		fields, err := decode(raw, 'b', 3)
		if err != nil {
			return "", err
		}
		b, err := fieldsBlob(fields)
		if err != nil {
			return "", err
		}
		p = b.Path
	} else {
		fields, err := decode(raw, 'd', 1)
		if err != nil {
			return "", err
		}
		p = fields[0]
	}
	if !safePath(p) || key(p) != name {
		return "", errors.New("invalid scheduled registry path")
	}
	return p, nil
}

// ScheduledFilter protects a user-visible path even when Git sees only a
// hashed registry pointer. Normal Git file/index conflicts are checked by checkout.
func ScheduledFilter(ctx context.Context, root string) (gitstore.AdditionFilter, error) {
	names, err := readScheduleNames(root)
	if err != nil {
		return nil, err
	}
	disputed := func(p string) (bool, error) {
		return false, fmt.Errorf("%w: peer change overlaps local files at %q", gitstore.ErrNeedsReview, p)
	}
	return func(p string, raw []byte) (bool, error) {
		if strings.HasPrefix(p, pointers+"/") {
			logical, err := logicalRecord(pointers, strings.TrimPrefix(p, pointers+"/"), raw)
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
			fields, err := decode(raw, 'b', 3)
			if err != nil {
				return false, err
			}
			b, err := fieldsBlob(fields)
			if err != nil {
				return false, err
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

func readAdditions(root string) ([]gitstore.Addition, error) {
	d, err := openDir(root, path.Dir(additionsJournal), false)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	f, err := openRegular(d, path.Base(additionsJournal))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var plan []gitstore.Addition
	err = json.NewDecoder(f).Decode(&plan)
	return plan, err
}

func resumeAdditions(ctx context.Context, root string, plan []gitstore.Addition, deferred *gitstore.PathSet) error {
	prepare := func(a gitstore.Addition) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if len(a.Record) == 0 {
			return safePath(a.Path) && !deferred.Overlaps(a.Path), nil
		}
		name, isPointer := strings.CutPrefix(a.Path, pointers+"/")
		if !isPointer {
			return false, errors.New("invalid pending blob pointer")
		}
		p, err := logicalRecord(pointers, name, a.Record)
		if err != nil {
			return false, err
		}
		if deferred.Overlaps(p) {
			return false, nil
		}
		// The original may have disappeared while the app was stopped. An
		// additions-only run never recreates it or enrolls a vanished original.
		d, err := openDir(root, path.Dir(p), false)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		defer d.Close()
		file, err := openRegular(d, path.Base(p))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		defer file.Close()
		fields, _ := decode(a.Record, 'b', 3)
		idx, err := identify(file)
		if err != nil {
			return false, err
		}
		if strconv.FormatInt(idx.Size, 10) != fields[2] {
			return false, nil
		}
		b := Blob{Path: p, CID: fields[1], Size: idx.Size}
		old, err := readOrigin(root, b)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if err != nil || old.Original != idx {
			cid, err := content.Hash(ctx, file)
			if err != nil {
				return false, err
			}
			if cid != b.CID {
				return false, nil
			}
		}
		err = createRecord(root, a.Path, a.Record)
		if errors.Is(err, os.ErrExist) { // Git verifies the existing file against the original plan.
			return true, nil
		}
		return err == nil, err
	}
	if err := gitstore.FinishAdditions(root, plan, prepare); err != nil {
		return err
	}
	return removeRecord(root, additionsJournal)
}

// CommitAdditions records genuinely new regular files in a HEAD-based commit.
// A private, fsynced intent lets an interrupted index write finish on reopen.
func CommitAdditions(ctx context.Context, root string, n *content.Node, rules Rules, applied map[string]string) error {
	names, err := readScheduleNames(root)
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
		if err := resumeAdditions(ctx, root, pending, deferred); err != nil {
			return err
		}
		names, err = readScheduleNames(root)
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
	for _, b := range cs.seen {
		if err := remember(root, b); err != nil {
			return err
		}
	}
	for _, s := range cs.origins {
		if err := saveNewOrigin(root, s); err != nil {
			return err
		}
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	if err := createRecord(root, additionsJournal, data); err != nil {
		return fmt.Errorf("save pending additions: %w", err)
	}
	return resumeAdditions(ctx, root, plan, deferred)
}

// Publish only to an absent name, so materializing a new pointer cannot
// replace someone else's concurrent edit to that registry entry.
func createRecord(root, p string, raw []byte) error {
	d, err := openDir(root, path.Dir(p), true)
	if err != nil {
		return err
	}
	defer d.Close()
	f, err := tempFile(d)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(int(d.Fd()), f.Name(), 0)
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = publish(d, f.Name(), path.Base(p)); err != nil {
		return err
	}
	return d.Sync()
}
