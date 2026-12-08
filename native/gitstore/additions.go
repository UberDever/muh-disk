package gitstore

/*
#include <stdlib.h>
#include "gitstore.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"unsafe"
)

// PathSet covers both exact names and file/directory conflicts. Its case
// matching follows the worktree index (including case-insensitive Android storage).
type PathSet struct {
	files map[string]string
	dirs  map[string]bool
	fold  bool
}

func NewPathSet() *PathSet {
	return &PathSet{files: make(map[string]string), dirs: make(map[string]bool)}
}
func (s *PathSet) EmptyCopy() *PathSet { n := NewPathSet(); n.fold = s.fold; return n }
func (s *PathSet) name(p string) string {
	if s.fold {
		return strings.ToLower(p)
	}
	return p
}
func (s *PathSet) Add(p string) { s.Reserve(p, "") }

// Reserve records which physical entry owns a logical name. Distinct owners
// at one folded name make the reservation unconditional.
func (s *PathSet) Reserve(p, owner string) {
	p = s.name(p)
	if old, exists := s.files[p]; exists && old != owner {
		owner = ""
	}
	s.files[p] = owner
	for dir := path.Dir(p); dir != "." && dir != "/"; dir = path.Dir(dir) {
		s.dirs[dir] = true
	}
}
func (s *PathSet) Has(p string) bool      { _, ok := s.files[s.name(p)]; return ok }
func (s *PathSet) Overlaps(p string) bool { return s.OverlapsExcept(p, "") }

// OverlapsExcept permits only an exact reservation by this owner.
func (s *PathSet) OverlapsExcept(p, owner string) bool {
	p = s.name(p)
	if s.dirs[p] {
		return true
	}
	if existing, ok := s.files[p]; ok && (owner == "" || owner != existing) {
		return true
	}
	for p = path.Dir(p); p != "." && p != "/"; p = path.Dir(p) {
		if _, ok := s.files[p]; ok {
			return true
		}
	}
	return false
}

func indexPaths(index *C.git_index, fold bool) *PathSet {
	set := NewPathSet()
	set.fold = fold
	for i, n := C.size_t(0), C.git_index_entrycount(index); i < n; i++ {
		set.Add(C.GoString(C.git_index_get_byindex(index, i).path))
	}
	return set
}

// TrackedPaths preserves the filesystem's case matching for index lookups.
func TrackedPaths(root string) (*PathSet, error) {
	var paths *PathSet
	err := open(root, false, func(r *C.git_repository) error {
		idx, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(idx)
		paths = indexPaths(idx, C.git_index_caps(idx)&C.GIT_INDEX_CAPABILITY_IGNORE_CASE != 0)
		return nil
	})
	return paths, err
}

// KnownPaths includes staged additions and staged removals as well as HEAD.
func KnownPaths(root string) (*PathSet, error) {
	var set *PathSet
	err := open(root, false, func(r *C.git_repository) error {
		idx, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(idx)
		set = indexPaths(idx, C.git_index_caps(idx)&C.GIT_INDEX_CAPABILITY_IGNORE_CASE != 0)
		var head *C.git_index
		if err := result("read committed paths", C.muh_head_index(&head, r)); err != nil {
			return err
		}
		defer C.git_index_free(head)
		for i, n := C.size_t(0), C.git_index_entrycount(head); i < n; i++ {
			set.Add(C.GoString(C.git_index_get_byindex(head, i).path))
		}
		return nil
	})
	return set, err
}

// Addition identifies the exact new Git object selected before a scheduled
// commit. Record holds the small generated registry pointer, if present.
type Addition struct {
	Path, OID string
	Mode      uint32
	Record    []byte `json:",omitempty"`
}

// The prepared index belongs to the repository, so libgit2 stores the blob in its ODB.
func stageRecord(index *C.git_index, name *C.char, p string, raw []byte) error {
	if len(raw) == 0 || len(raw) > 32<<10 {
		return errors.New("invalid registry record size")
	}
	var entry C.git_index_entry
	entry.path, entry.mode = name, C.GIT_FILEMODE_BLOB
	return result("stage registry "+p, C.git_index_add_from_buffer(index, &entry, unsafe.Pointer(&raw[0]), C.size_t(len(raw))))
}

func entrySnapshot(idx *C.git_index, root, p string) (Addition, error) {
	if err := validPath(p); err != nil {
		return Addition{}, err
	}
	exists, err := realFile(root, p)
	if err != nil {
		return Addition{}, err
	}
	if !exists {
		return Addition{}, os.ErrNotExist
	}
	name := C.CString(p)
	defer C.free(unsafe.Pointer(name))
	if err := result("snapshot "+p, C.git_index_add_bypath(idx, name)); err != nil {
		return Addition{}, err
	}
	e := C.git_index_get_bypath(idx, name, 0)
	if e == nil {
		return Addition{}, fmt.Errorf("missing Git entry for %q", p)
	}
	return Addition{Path: p, OID: C.GoString(C.git_oid_tostr_s(&e.id)), Mode: uint32(e.mode)}, nil
}

// PlanAdditions reads source bytes without writing to the user's index.
func PlanAdditions(root string, paths []string, records map[string][]byte) ([]Addition, error) {
	known, err := KnownPaths(root)
	if err != nil {
		return nil, err
	}
	var plan []Addition
	err = edit(root, func(r *C.git_repository) error {
		idx, e := indexOf(r)
		if e != nil {
			return e
		}
		defer C.git_index_free(idx)
		if C.git_index_has_conflicts(idx) != 0 {
			return fmt.Errorf("%w: resolve the current Git index conflicts", ErrNeedsReview)
		}
		for _, p := range paths {
			if known.Overlaps(p) {
				continue
			}
			if err := validPath(p); err != nil {
				return err
			}
			if raw, ok := records[p]; ok {
				if !strings.HasPrefix(p, ".muh-disk/blobs/") || len(raw) == 0 || len(raw) > 32<<10 {
					return errors.New("invalid generated blob pointer")
				}
				var id C.git_oid
				if err := result("hash blob pointer", C.git_odb_hash(&id, unsafe.Pointer(&raw[0]), C.size_t(len(raw)), C.GIT_OBJECT_BLOB)); err != nil {
					return err
				}
				plan = append(plan, Addition{Path: p, OID: C.GoString(C.git_oid_tostr_s(&id)), Mode: uint32(C.GIT_FILEMODE_BLOB), Record: raw})
			} else {
				a, err := entrySnapshot(idx, root, p)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
				plan = append(plan, a)
			}
		}
		return nil
	})
	return plan, err
}

func availableForAddition(idx *C.git_index, paths *PathSet, a Addition) bool {
	if !paths.Overlaps(a.Path) {
		return true
	}
	p := C.CString(a.Path)
	defer C.free(unsafe.Pointer(p))
	entry := C.git_index_get_bypath(idx, p, 0)
	return matchesAddition(entry, a)
}

// AdditionState reports whether the exact planned Git version remains staged
// and whether that version has already reached the checked-out branch.
type AdditionState struct{ Staged, Committed bool }

func AdditionStates(root string, plan []Addition) (map[string]AdditionState, error) {
	states := make(map[string]AdditionState, len(plan))
	err := open(root, false, func(r *C.git_repository) error {
		idx, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(idx)
		var head *C.git_index
		if err := result("read committed additions", C.muh_head_index(&head, r)); err != nil {
			return err
		}
		defer C.git_index_free(head)
		for _, a := range plan {
			if err := validPath(a.Path); err != nil {
				return err
			}
			if len(a.Record) > 0 {
				var id C.git_oid
				if len(a.Record) > 32<<10 || a.Mode != uint32(C.GIT_FILEMODE_BLOB) {
					return errors.New("invalid scheduled pointer")
				}
				if err := result("verify pending pointer", C.git_odb_hash(&id, unsafe.Pointer(&a.Record[0]), C.size_t(len(a.Record)), C.GIT_OBJECT_BLOB)); err != nil {
					return err
				}
				if C.GoString(C.git_oid_tostr_s(&id)) != a.OID {
					return errors.New("pending pointer differs from the planned Git object")
				}
			}
			name := C.CString(a.Path)
			staged := matchesAddition(C.git_index_get_bypath(idx, name, 0), a)
			committed := matchesAddition(C.git_index_get_bypath(head, name, 0), a)
			C.free(unsafe.Pointer(name))
			states[a.Path] = AdditionState{staged, committed}
		}
		return nil
	})
	return states, err
}

func matchesAddition(e *C.git_index_entry, a Addition) bool {
	return e != nil && C.GoString(e.path) == a.Path && uint32(e.mode) == a.Mode && C.GoString(C.git_oid_tostr_s(&e.id)) == a.OID
}

// FinishAdditions rechecks HEAD, index, mode and bytes for every planned path.
// A matching stage from an interrupted attempt can be completed. Other stages
// and edits keep their original bytes. prepare materializes eligible pointers.
func FinishAdditions(root string, plan []Addition, prepare func(Addition) (bool, error)) error {
	return FinishReservedAdditions(root, plan, prepare, nil)
}

// FinishReservedAdditions checks logical reservations against the current
// worktree, index and HEAD under the Git writer lock. Generated records can
// enter Git directly, leaving publication of their working copies until commit.
func FinishReservedAdditions(root string, plan []Addition, prepare func(Addition) (bool, error), reserve func(Addition) (bool, error)) error {
	return edit(root, func(r *C.git_repository) error {
		probe, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(probe)
		if C.git_index_has_conflicts(probe) != 0 {
			return fmt.Errorf("%w: resolve the current Git index conflicts", ErrNeedsReview)
		}
		var initial *C.git_index
		if err := result("read committed additions", C.muh_head_index(&initial, r)); err != nil {
			return err
		}
		defer C.git_index_free(initial)
		fold := C.git_index_caps(probe)&C.GIT_INDEX_CAPABILITY_IGNORE_CASE != 0
		initialHead, initialStages := indexPaths(initial, fold), indexPaths(probe, fold)
		var ready []Addition
		// Hash before locking: an unrelated external git add must remain possible
		// while a large set of candidates is being prepared.
		for _, a := range plan {
			if err := validPath(a.Path); err != nil {
				return err
			}
			if initialHead.Overlaps(a.Path) || !availableForAddition(probe, initialStages, a) {
				continue
			}
			ok, err := prepare(a)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			var got Addition
			if reserve != nil && len(a.Record) > 0 {
				if !strings.HasPrefix(a.Path, ".muh-disk/blobs/") {
					return errors.New("invalid scheduled pointer path")
				}
				name := C.CString(a.Path)
				err := stageRecord(probe, name, a.Path, a.Record)
				v := indexedVersion(probe, name)
				C.free(unsafe.Pointer(name))
				if err != nil {
					return err
				}
				got = Addition{OID: C.GoString(C.git_oid_tostr_s(&v.id)), Mode: uint32(v.mode)}
				if got.OID != a.OID || got.Mode != a.Mode {
					return errors.New("pending pointer differs from the planned Git object")
				}
			} else {
				got, err = entrySnapshot(probe, root, a.Path)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
			}
			if got.OID == a.OID && got.Mode == a.Mode {
				ready = append(ready, a)
			}
		}
		if len(ready) == 0 {
			return nil
		}
		return withLockedIndex(r, func(idx *C.git_index, publish func() error) error {
			expected, err := Head(root)
			if err != nil {
				return err
			}
			var subset *C.git_index
			if err := result("open additions index", C.muh_head_index(&subset, r)); err != nil {
				return err
			}
			defer C.git_index_free(subset)
			head, staged := indexPaths(subset, fold), indexPaths(idx, fold)
			changed := false
			for _, a := range ready {
				if head.Overlaps(a.Path) {
					continue
				}
				p := C.CString(a.Path)
				entry := C.git_index_get_bypath(probe, p, 0)
				C.free(unsafe.Pointer(p))
				if !matchesAddition(entry, a) {
					continue
				}
				if !availableForAddition(idx, staged, a) {
					continue
				}
				if reserve != nil {
					ok, err := reserve(a)
					if err != nil {
						return err
					}
					if !ok {
						continue
					}
				}
				for _, target := range []*C.git_index{subset, idx} {
					if err := result("apply scheduled addition", C.git_index_add(target, entry)); err != nil {
						return err
					}
				}
				head.Add(a.Path)
				staged.Add(a.Path)
				changed = true
			}
			if !changed {
				return nil
			}
			if err := publish(); err != nil {
				return err
			}
			msg, old := C.CString("Add new files"), C.CString(expected)
			defer C.free(unsafe.Pointer(msg))
			defer C.free(unsafe.Pointer(old))
			return result("commit new files", C.muh_commit_index_expected(r, subset, msg, old))
		})
	})
}

// FilesAtIndex supplies staged registry names even when the working pointer
// has been deleted or edited outside muh-disk.
func FilesAtIndex(root, dir string) (map[string][]byte, error) {
	if dir != ".muh-disk/blobs" && dir != ".muh-disk/deleted" {
		return nil, errors.New("invalid registry directory")
	}
	out := make(map[string][]byte)
	err := open(root, false, func(r *C.git_repository) error {
		idx, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(idx)
		if C.git_index_has_conflicts(idx) != 0 {
			return fmt.Errorf("%w: resolve the current Git index conflicts", ErrNeedsReview)
		}
		for i, n := C.size_t(0), C.git_index_entrycount(idx); i < n; i++ {
			e := C.git_index_get_byindex(idx, i)
			name, ok := strings.CutPrefix(C.GoString(e.path), dir+"/")
			if !ok {
				continue
			}
			if strings.ContainsRune(name, '/') || e.mode != C.GIT_FILEMODE_BLOB {
				return fmt.Errorf("invalid registry entry %q", name)
			}
			out[name], err = readRegistryBlob(r, &e.id, name)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// VisitDeferredPaths reads the fetched (including partially integrated) tip
// unless the engine already recorded that exact commit as fully applied.
func VisitDeferredPaths(root, peer, applied string, visit func(path string, record []byte) error) error {
	return open(root, false, func(r *C.git_repository) error {
		name := C.CString(trackingRef(peer))
		defer C.free(unsafe.Pointer(name))
		var oid C.git_oid
		code := C.git_reference_name_to_id(&oid, r, name)
		if code == C.GIT_ENOTFOUND {
			return nil
		}
		if err := result("read fetched peer", code); err != nil {
			return err
		}
		if C.GoString(C.git_oid_tostr_s(&oid)) == applied {
			return nil
		}
		var commit *C.git_commit
		if err := result("read deferred commit", C.git_commit_lookup(&commit, r, &oid)); err != nil {
			return err
		}
		defer C.git_commit_free(commit)
		var tree *C.git_tree
		if err := result("read deferred tree", C.git_commit_tree(&tree, commit)); err != nil {
			return err
		}
		defer C.git_tree_free(tree)
		var idx *C.git_index
		if err := result("open deferred index", C.git_index_new(&idx)); err != nil {
			return err
		}
		defer C.git_index_free(idx)
		if err := result("load deferred paths", C.git_index_read_tree(idx, tree)); err != nil {
			return err
		}
		for i, n := C.size_t(0), C.git_index_entrycount(idx); i < n; i++ {
			e := C.git_index_get_byindex(idx, i)
			p := C.GoString(e.path)
			var raw []byte
			if strings.HasPrefix(p, ".muh-disk/blobs/") || strings.HasPrefix(p, ".muh-disk/deleted/") {
				var err error
				raw, err = readRegistryBlob(r, &e.id, p)
				if err != nil {
					return err
				}
			}
			if err := visit(p, raw); err != nil {
				return err
			}
		}
		return nil
	})
}
