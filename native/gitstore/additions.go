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
	"path/filepath"
	"strings"
	"unsafe"
)

// PathSet covers both exact names and file/directory conflicts. Its case
// matching follows the worktree index (including case-insensitive Android storage).
type PathSet struct {
	files, dirs map[string]bool
	fold        bool
}

func NewPathSet() *PathSet {
	return &PathSet{files: make(map[string]bool), dirs: make(map[string]bool)}
}
func (s *PathSet) EmptyCopy() *PathSet { n := NewPathSet(); n.fold = s.fold; return n }
func (s *PathSet) name(p string) string {
	if s.fold {
		return strings.ToLower(p)
	}
	return p
}
func (s *PathSet) Add(p string) {
	p = s.name(p)
	s.files[p] = true
	for dir := path.Dir(p); dir != "." && dir != "/"; dir = path.Dir(dir) {
		s.dirs[dir] = true
	}
}
func (s *PathSet) Has(p string) bool { return s.files[s.name(p)] }
func (s *PathSet) Overlaps(p string) bool {
	p = s.name(p)
	if s.dirs[p] {
		return true
	}
	for ; p != "." && p != "/"; p = path.Dir(p) {
		if s.files[p] {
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
	return entry != nil && uint32(entry.mode) == a.Mode && C.GoString(C.git_oid_tostr_s(&entry.id)) == a.OID
}

// FinishAdditions rechecks HEAD, index, mode and bytes for every planned path.
// A matching stage from an interrupted attempt can be completed. Other stages
// and edits keep their original bytes. prepare materializes eligible pointers.
func FinishAdditions(root string, plan []Addition, prepare func(Addition) (bool, error)) error {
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
			got, err := entrySnapshot(probe, root, a.Path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if got.OID == a.OID && got.Mode == a.Mode {
				ready = append(ready, a)
			}
		}
		if len(ready) == 0 {
			return nil
		}
		gitdir := filepath.Clean(C.GoString(C.git_repository_path(r)))
		unlock, err := lockAdditionIndex(gitdir)
		if err != nil {
			return err
		}
		defer unlock()
		// Read the latest real index only after acquiring Git's normal writer
		// lock. Publish it atomically, retaining unrelated entries and extensions.
		dir, err := os.MkdirTemp(gitdir, ".muh-index-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		indexPath := filepath.Join(gitdir, "index")
		tmp := filepath.Join(dir, "index")
		if err := copyIndex(indexPath, tmp); err != nil {
			return err
		}
		name := C.CString(tmp)
		defer C.free(unsafe.Pointer(name))
		var idx *C.git_index
		if err := result("open latest index", C.git_index_open(&idx, name)); err != nil {
			return err
		}
		defer C.git_index_free(idx)
		if C.git_index_has_conflicts(idx) != 0 {
			return fmt.Errorf("%w: resolve the current Git index conflicts", ErrNeedsReview)
		}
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
			if entry == nil {
				return fmt.Errorf("missing prepared entry for %q", a.Path)
			}
			if !availableForAddition(idx, staged, a) {
				continue
			}
			for _, target := range []*C.git_index{subset, idx} {
				if err := result("apply scheduled addition", C.git_index_add(target, entry)); err != nil {
					return err
				}
			}
			changed = true
		}
		if !changed {
			return nil
		}
		if err := result("write additions to index", C.git_index_write(idx)); err != nil {
			return err
		}
		// Preserve the private intent on any failure between index write and ref
		// publication, so an exact matching stage can finish on the next run.
		f, err := os.Open(tmp)
		if err != nil {
			return err
		}
		err = errors.Join(f.Sync(), f.Close())
		if err != nil {
			return err
		}
		if err := os.Rename(tmp, indexPath); err != nil {
			return err
		}
		d, err := os.Open(gitdir)
		if err != nil {
			return err
		}
		err = errors.Join(d.Sync(), d.Close())
		if err != nil {
			return err
		}
		msg, old := C.CString("Add new files"), C.CString(expected)
		defer C.free(unsafe.Pointer(msg))
		defer C.free(unsafe.Pointer(old))
		return result("commit new files", C.muh_commit_index_expected(r, subset, msg, old))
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
		for i, n := C.size_t(0), C.git_index_entrycount(idx); i < n; i++ {
			e := C.git_index_get_byindex(idx, i)
			name, ok := strings.CutPrefix(C.GoString(e.path), dir+"/")
			if !ok {
				continue
			}
			if strings.ContainsRune(name, '/') || e.mode != C.GIT_FILEMODE_BLOB {
				return fmt.Errorf("invalid registry entry %q", name)
			}
			var blob *C.git_blob
			if err := result("read staged record", C.git_blob_lookup(&blob, r, &e.id)); err != nil {
				return err
			}
			size := C.git_blob_rawsize(blob)
			if size > 32<<10 {
				C.git_blob_free(blob)
				return fmt.Errorf("staged record %q exceeds 32 KiB", name)
			}
			out[name] = C.GoBytes(C.git_blob_rawcontent(blob), C.int(size))
			C.git_blob_free(blob)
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
				var blob *C.git_blob
				if err := result("read deferred registry record", C.git_blob_lookup(&blob, r, &e.id)); err != nil {
					return err
				}
				size := C.git_blob_rawsize(blob)
				if size > 32<<10 {
					C.git_blob_free(blob)
					return fmt.Errorf("deferred record %q exceeds 32 KiB", p)
				}
				raw = C.GoBytes(C.git_blob_rawcontent(blob), C.int(size))
				C.git_blob_free(blob)
			}
			if err := visit(p, raw); err != nil {
				return err
			}
		}
		return nil
	})
}
