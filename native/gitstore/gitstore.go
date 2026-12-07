// Package gitstore operates on a user's local worktree using libgit2.
// Callers serialize multi-step transactions for each repository.
package gitstore

/*
#cgo pkg-config: libgit2
#include <stdlib.h>
#include "gitstore.h"
*/
import "C"

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/cgo"
	"strings"
	"sync"
	"unsafe"
)

// ErrConflict indicates overlapping committed edits or a checkout blocked by
// local files. The peer's tracking ref is kept for inspection or resolution.
var ErrConflict = errors.New("integration conflict")

var started sync.Once
var startErr error

func result(op string, code C.int) error {
	if code >= 0 {
		return nil
	}
	msg := "operation failed"
	if last := C.git_error_last(); last != nil && last.message != nil {
		msg = C.GoString(last.message)
	}
	if code == C.GIT_ECONFLICT || code == C.GIT_EMERGECONFLICT {
		return fmt.Errorf("%s: %w: %s", op, ErrConflict, msg)
	}
	return fmt.Errorf("%s: %s (%d)", op, msg, code)
}

func open(root string, create bool, fn func(*C.git_repository) error) error {
	// libgit2 keeps the last error in thread-local storage.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	started.Do(func() { startErr = result("initialize libgit2", C.muh_start()) })
	if startErr != nil {
		return startErr
	}
	path, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if create {
		if err := os.MkdirAll(path, 0755); err != nil {
			return err
		}
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	gitdir := filepath.Join(path, ".git")
	gitInfo, err := os.Lstat(gitdir)
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	if create && errors.Is(err, os.ErrNotExist) {
		if _, err := os.Stat(filepath.Join(path, "HEAD")); err == nil {
			if _, err := os.Stat(filepath.Join(path, "objects")); err == nil {
				return errors.New("select a worktree directory; this appears to be a bare repository")
			}
		}
		// Avoid silently creating a new repository inside an existing one.
		for parent := filepath.Dir(path); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
			marker := filepath.Join(parent, ".git")
			info, _ := os.Lstat(marker)
			_, headErr := os.Stat(filepath.Join(marker, "HEAD"))
			if (info != nil && !info.IsDir()) || headErr == nil {
				return errors.New("select the repository root or a directory outside an existing worktree")
			}
		}
		if err := result("initialize worktree", C.muh_init(name)); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("open worktree: %w", err)
	} else if !gitInfo.IsDir() {
		return errors.New("this worktree requires a .git directory at its root")
	}
	var r *C.git_repository
	if err := result("open worktree", C.git_repository_open_ext(&r, name, C.GIT_REPOSITORY_OPEN_NO_SEARCH, nil)); err != nil {
		return err
	}
	defer C.git_repository_free(r)
	worktree := C.git_repository_workdir(r)
	if worktree == nil || filepath.Clean(C.GoString(worktree)) != path || filepath.Clean(C.GoString(C.git_repository_path(r))) != gitdir {
		return errors.New("repository is bare or points outside the selected worktree")
	}
	return fn(r)
}

func edit(root string, fn func(*C.git_repository) error) error {
	return open(root, false, func(r *C.git_repository) error {
		if err := result("edit repository", C.muh_editable(r)); err != nil {
			return err
		}
		return fn(r)
	})
}

// Init initializes an unborn main branch or reopens the existing worktree.
func Init(root string) error { return open(root, true, func(*C.git_repository) error { return nil }) }

// Open validates the selected worktree without creating files.
func Open(root string) error {
	return open(root, false, func(r *C.git_repository) error { return result("read shared metadata format", C.muh_check_registry(r)) })
}

func Head(root string) (string, error) {
	var head string
	err := open(root, false, func(r *C.git_repository) error {
		var ref *C.git_reference
		code := C.git_repository_head(&ref, r)
		if code == C.GIT_EUNBORNBRANCH {
			return nil
		}
		if err := result("read HEAD", code); err != nil {
			return err
		}
		defer C.git_reference_free(ref)
		head = C.GoString(C.git_oid_tostr_s(C.git_reference_target(ref)))
		return nil
	})
	return head, err
}

func validPath(path string) error {
	if !filepath.IsLocal(path) || path == "." || filepath.Clean(path) != path || strings.ContainsAny(path, "\\\x00") {
		return fmt.Errorf("invalid worktree path %q", path)
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if strings.EqualFold(part, ".git") {
			return fmt.Errorf("reserved Git path %q", path)
		}
	}
	if strings.EqualFold(parts[0], ".muh-disk") && (parts[0] != ".muh-disk" || len(parts) < 3 ||
		(parts[1] != "blobs" && parts[1] != "receipts" && parts[1] != "deleted")) {
		return fmt.Errorf("reserved muh-disk path %q", path)
	}
	return nil
}

func realFile(root, path string) (bool, error) {
	parent := root
	parts := strings.Split(path, "/")
	for i, name := range parts {
		parent = filepath.Join(parent, name)
		info, err := os.Lstat(parent)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("symbolic link in worktree path %q", path)
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() {
			return false, fmt.Errorf("expected a regular file at %q", path)
		}
	}
	return true, nil
}

func addPath(index *C.git_index, root, path string, remove bool) error {
	if err := validPath(path); err != nil {
		return err
	}
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	if !remove {
		exists, err := realFile(root, path)
		if err != nil {
			return err
		}
		if exists {
			return result("stage "+path, C.git_index_add_bypath(index, name))
		}
	}
	code := C.git_index_remove_bypath(index, name)
	if code == C.GIT_ENOTFOUND {
		return nil
	}
	return result("untrack "+path, code)
}

func indexOf(r *C.git_repository) (*C.git_index, error) {
	var index *C.git_index
	code := C.git_repository_index(&index, r)
	return index, result("open index", code)
}

// WithIndexLock serializes recovery against standard Git index writers.
func WithIndexLock(root string, fn func() error) error {
	return edit(root, func(r *C.git_repository) error {
		unlock, err := lockAdditionIndex(filepath.Clean(C.GoString(C.git_repository_path(r))))
		if err != nil {
			return err
		}
		defer unlock()
		return fn()
	})
}

// withLockedIndex copies the latest index under Git's writer lock. The callback
// may publish the copy and advance a related ref before releasing the lock.
func withLockedIndex(r *C.git_repository, fn func(*C.git_index, func() error) error) error {
	gitdir := filepath.Clean(C.GoString(C.git_repository_path(r)))
	unlock, err := lockAdditionIndex(gitdir)
	if err != nil {
		return err
	}
	defer unlock()
	dir, err := os.MkdirTemp(gitdir, ".muh-index-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	real, tmp := filepath.Join(gitdir, "index"), filepath.Join(dir, "index")
	if err := copyIndex(real, tmp); err != nil {
		return err
	}
	name := C.CString(tmp)
	defer C.free(unsafe.Pointer(name))
	var index *C.git_index
	if err := result("open latest index", C.git_index_open(&index, name)); err != nil {
		return err
	}
	defer C.git_index_free(index)
	if C.git_index_has_conflicts(index) != 0 {
		return fmt.Errorf("%w: resolve the current Git index conflicts", ErrNeedsReview)
	}
	return fn(index, func() error {
		if err := result("write index", C.git_index_write(index)); err != nil {
			return err
		}
		f, err := os.Open(tmp)
		if err != nil {
			return err
		}
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			return err
		}
		if err := os.Rename(tmp, real); err != nil {
			return err
		}
		d, err := os.Open(gitdir)
		if err != nil {
			return err
		}
		defer d.Close()
		return d.Sync()
	})
}

type indexVersion struct {
	id   C.git_oid
	mode C.uint32_t
}

func indexedVersion(index *C.git_index, name *C.char) indexVersion {
	if entry := C.git_index_get_bypath(index, name, 0); entry != nil {
		return indexVersion{entry.id, entry.mode}
	}
	return indexVersion{}
}

// ReviewIndex pins the exact entries present when a worktree review starts.
type ReviewIndex struct {
	entries  map[string]indexVersion
	checksum C.git_oid
	paths    []string
	fold     bool
}

func (s *ReviewIndex) Paths() []string   { return s.paths }
func (s *ReviewIndex) PathSet() *PathSet { paths := NewPathSet(); paths.fold = s.fold; return paths }

func indexSnapshot(idx *C.git_index) *ReviewIndex {
	n := C.git_index_entrycount(idx)
	s := &ReviewIndex{entries: make(map[string]indexVersion, n), paths: make([]string, 0, n), checksum: *C.git_index_checksum(idx), fold: C.git_index_caps(idx)&C.GIT_INDEX_CAPABILITY_IGNORE_CASE != 0}
	for i := C.size_t(0); i < n; i++ {
		e := C.git_index_get_byindex(idx, i)
		p := C.GoString(e.path)
		s.paths = append(s.paths, p)
		s.entries[p] = indexVersion{e.id, e.mode}
	}
	return s
}

func ReadReviewIndex(root string) (*ReviewIndex, error) {
	var snapshot *ReviewIndex
	err := open(root, false, func(r *C.git_repository) error {
		idx, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(idx)
		snapshot = indexSnapshot(idx)
		return nil
	})
	return snapshot, err
}

// CheckChanges runs under the publication lock. An independent stage can
// change either a Git path or the logical name encoded by a registry record.
func (s *ReviewIndex) CheckChanges(root string, inspect func(string, []byte) error) error {
	return open(root, false, func(r *C.git_repository) error {
		idx, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(idx)
		checksum := *C.git_index_checksum(idx)
		if checksum != (C.git_oid{}) && checksum == s.checksum {
			return nil
		}
		now := indexSnapshot(idx)
		visit := func(first, second map[string]indexVersion) error {
			for p, v := range first {
				if second[p] == v {
					continue
				}
				var raw []byte
				if strings.HasPrefix(p, ".muh-disk/") {
					if !strings.HasPrefix(p, ".muh-disk/blobs/") && !strings.HasPrefix(p, ".muh-disk/deleted/") {
						continue
					}
					raw, err = readRegistryBlob(r, &v.id, p)
					if err != nil {
						return err
					}
				}
				if err := inspect(p, raw); err != nil {
					return err
				}
			}
			return nil
		}
		if err := visit(now.entries, s.entries); err != nil {
			return err
		}
		return visit(s.entries, now.entries)
	})
}

// IndexRecords reads only the named small registry entries, including absences.
func IndexRecords(root string, paths []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(paths))
	err := open(root, false, func(r *C.git_repository) error {
		idx, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(idx)
		for _, p := range paths {
			if err := validPath(p); err != nil {
				return err
			}
			if !strings.HasPrefix(p, ".muh-disk/") {
				return fmt.Errorf("invalid registry path %q", p)
			}
			name := C.CString(p)
			entry := C.git_index_get_bypath(idx, name, 0)
			C.free(unsafe.Pointer(name))
			if entry != nil {
				if entry.mode != C.GIT_FILEMODE_BLOB {
					return fmt.Errorf("invalid registry mode for %q", p)
				}
				out[p], err = readRegistryBlob(r, &entry.id, p)
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	return out, err
}

// StageChanges applies exact additions and removals to one atomic index write.
// A path in untrack is removed from the index while retaining its worktree file.
func StageChanges(root string, paths, untrack []string) error {
	return StageRecords(root, paths, untrack, nil, nil)
}

// StageRecords stages generated registry bytes directly. A nil record removes
// its entry. Before publication the caller can persist its worktree recovery
// intent under the same writer lock. File hashing happens outside the lock.
func StageRecords(root string, paths, untrack []string, records map[string][]byte, transaction func(publish func() error) error) error {
	return edit(root, func(r *C.git_repository) error {
		probe, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(probe)
		before := make(map[string]indexVersion, len(paths)+len(untrack))
		for _, group := range [][]string{paths, untrack} {
			for _, p := range group {
				if err := validPath(p); err != nil {
					return err
				}
				name := C.CString(p)
				before[p] = indexedVersion(probe, name)
				C.free(unsafe.Pointer(name))
			}
		}
		prepare := func(p string, remove bool) error {
			raw, generated := records[p]
			if !generated {
				return addPath(probe, root, p, remove)
			}
			if !strings.HasPrefix(p, ".muh-disk/") {
				return errors.New("invalid registry path")
			}
			if raw == nil {
				return addPath(probe, root, p, true)
			}
			name := C.CString(p)
			defer C.free(unsafe.Pointer(name))
			return stageRecord(probe, name, p, raw)
		}
		for _, p := range paths {
			if err := prepare(p, false); err != nil {
				return err
			}
		}
		for _, p := range untrack {
			if err := prepare(p, true); err != nil {
				return err
			}
		}
		return withLockedIndex(r, func(latest *C.git_index, publish func() error) error {
			// Keep disjoint stages and refuse a new path that would silently
			// evict somebody else's staged parent or child.
			additions := NewPathSet()
			additions.fold = C.git_index_caps(probe)&C.GIT_INDEX_CAPABILITY_IGNORE_CASE != 0
			var add []*C.git_index_entry
			for p, old := range before {
				name := C.CString(p)
				entry := C.git_index_get_bypath(probe, name, 0)
				current := indexedVersion(latest, name)
				if current != old && current != indexedVersion(probe, name) {
					C.free(unsafe.Pointer(name))
					return fmt.Errorf("Git index changed at %q during staging; review and retry", p)
				}
				var rc C.int
				if entry == nil {
					rc = C.git_index_remove_bypath(latest, name)
				} else {
					add = append(add, entry)
					additions.Add(p)
				}
				C.free(unsafe.Pointer(name))
				if rc != C.GIT_ENOTFOUND {
					if err := result("untrack "+p, rc); err != nil {
						return err
					}
				}
			}
			for i, n := C.size_t(0), C.git_index_entrycount(latest); i < n; i++ {
				p := C.GoString(C.git_index_get_byindex(latest, i).path)
				if _, selected := before[p]; !selected && additions.Overlaps(p) {
					return fmt.Errorf("reviewed paths overlap staged entry %q", p)
				}
			}
			for _, entry := range add {
				if err := result("apply reviewed entry", C.git_index_add(latest, entry)); err != nil {
					return err
				}
			}
			if transaction != nil {
				return transaction(publish)
			}
			return publish()
		})
	})
}
func Stage(root string, paths []string) error   { return StageChanges(root, paths, nil) }
func Untrack(root string, paths []string) error { return StageChanges(root, nil, paths) }

func Tracked(root string) ([]string, error) {
	var paths []string
	err := open(root, false, func(r *C.git_repository) error {
		idx, err := indexOf(r)
		if err != nil {
			return err
		}
		defer C.git_index_free(idx)
		for i, n := C.size_t(0), C.git_index_entrycount(idx); i < n; i++ {
			entry := C.git_index_get_byindex(idx, i)
			paths = append(paths, C.GoString(entry.path))
		}
		return nil
	})
	return paths, err
}

func Ignored(root, path string) (bool, error) {
	var ignored bool
	err := WithIgnoreCheck(root, func(check func(string) (bool, error)) error {
		var err error
		ignored, err = check(path)
		return err
	})
	return ignored, err
}

// WithIgnoreCheck reuses libgit2's parsed ignore rules for one worktree walk.
func WithIgnoreCheck(root string, walk func(ignored func(string) (bool, error)) error) error {
	return open(root, false, func(r *C.git_repository) error {
		return walk(func(path string) (bool, error) {
			name := C.CString(path)
			defer C.free(unsafe.Pointer(name))
			var ignored C.int
			err := result("check ignore rules", C.git_ignore_path_is_ignored(&ignored, r, name))
			return ignored != 0, err
		})
	})
}

func Commit(root, message string) error {
	return edit(root, func(r *C.git_repository) error {
		msg := C.CString(message)
		defer C.free(unsafe.Pointer(msg))
		return result("commit", C.muh_commit(r, msg))
	})
}

// CommitOnly snapshots selected files into HEAD, retaining all other staged
// changes. Used for asynchronous delivery receipts while a commit is queued.
func CommitOnly(root, message string, paths []string) error {
	return StageRecords(root, paths, nil, nil, func(publish func() error) error {
		if err := publish(); err != nil {
			return err
		}
		return edit(root, func(r *C.git_repository) error {
			expected, err := Head(root)
			if err != nil {
				return err
			}
			idx, err := indexOf(r)
			if err != nil {
				return err
			}
			defer C.git_index_free(idx)
			var subset *C.git_index
			if err := result("open receipt index", C.muh_head_index(&subset, r)); err != nil {
				return err
			}
			defer C.git_index_free(subset)
			for _, p := range paths {
				name := C.CString(p)
				entry := C.git_index_get_bypath(idx, name, 0)
				var code C.int
				if entry != nil {
					code = C.git_index_add(subset, entry)
				} else {
					code = C.git_index_remove_bypath(subset, name)
				}
				C.free(unsafe.Pointer(name))
				if code != C.GIT_ENOTFOUND {
					if err := result("stage receipt", code); err != nil {
						return err
					}
				}
			}
			msg, old := C.CString(message), C.CString(expected)
			defer C.free(unsafe.Pointer(msg))
			defer C.free(unsafe.Pointer(old))
			return result("commit receipt", C.muh_commit_index_expected(r, subset, msg, old))
		})
	})
}

type packWriter struct {
	dest io.Writer
	err  error
}

//export muhGoWrite
func muhGoWrite(handle C.uintptr_t, buf unsafe.Pointer, n C.size_t) C.int {
	w := cgo.Handle(handle).Value().(*packWriter)
	written, err := w.dest.Write(unsafe.Slice((*byte)(buf), int(n)))
	if err == nil && written != int(n) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.err = err
		return C.GIT_EUSER
	}
	return 0
}

func Export(root string, w io.Writer) error {
	if w == nil {
		return errors.New("pack writer required")
	}
	return open(root, false, func(r *C.git_repository) error {
		writer := &packWriter{dest: w}
		handle := cgo.NewHandle(writer)
		defer handle.Delete()
		code := C.muh_export(r, C.uintptr_t(handle))
		if writer.err != nil {
			return writer.err
		}
		return result("export Git pack", code)
	})
}

func importPack(r *C.git_repository, src io.Reader) error {
	var db *C.git_odb
	if err := result("open object database", C.git_repository_odb(&db, r)); err != nil {
		return err
	}
	defer C.git_odb_free(db)
	var pack *C.git_odb_writepack
	if err := result("open Git pack", C.git_odb_write_pack(&pack, db, nil, nil)); err != nil {
		return err
	}
	defer C.muh_free_pack(pack)
	var stats C.git_indexer_progress
	buf := make([]byte, 64*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if e := result("import Git pack", C.muh_append(pack, unsafe.Pointer(&buf[0]), C.size_t(n), &stats)); e != nil {
				return e
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if err := result("verify Git pack", C.muh_finish(pack, &stats)); err != nil {
		return err
	}
	return result("refresh packed objects", C.git_odb_refresh(db))
}

func trackingRef(peer string) string {
	return fmt.Sprintf("refs/remotes/muh-disk/%x", sha256.Sum256([]byte(peer)))
}

// Integrate imports a full pack and advertised tip, then fast-forwards or
// three-way merges. A failed transfer never advances refs.
func Integrate(root, peer, tip string, src io.Reader) error {
	return integrate(root, peer, tip, src, false, nil)
}

func integrate(root, peer, tip string, src io.Reader, scheduled bool, allow AdditionFilter) error {
	if peer == "" || len(tip) != 40 {
		return errors.New("peer and SHA-1 Git commit ID required")
	}
	if _, err := hex.DecodeString(tip); err != nil {
		return err
	}
	if src == nil {
		return errors.New("Git pack reader required")
	}
	return edit(root, func(r *C.git_repository) error {
		if err := importPack(r, src); err != nil {
			return err
		}
		ref := C.CString(trackingRef(peer))
		defer C.free(unsafe.Pointer(ref))
		hex := C.CString(tip)
		defer C.free(unsafe.Pointer(hex))
		if err := result("record fetched peer", C.muh_fetch(r, ref, hex)); err != nil {
			return err
		}
		if scheduled {
			return scheduledIntegration(r, ref, hex, allow)
		}
		return result("integrate peer", C.muh_integrate(r, ref, 0))
	})
}

// Resolve chooses a side for conflicting paths only. Other changes from both
// branches participate in the ordinary three-way merge.
func Resolve(root, peer, choice string) error {
	var side C.int
	switch choice {
	case "retry":
		side = 0
	case "local":
		side = 1
	case "peer":
		side = 2
	default:
		return errors.New("choose retry, local or peer")
	}
	return edit(root, func(r *C.git_repository) error {
		ref := C.CString(trackingRef(peer))
		defer C.free(unsafe.Pointer(ref))
		return result("resolve peer", C.muh_integrate(r, ref, side))
	})
}

func readRegistryBlob(repo *C.git_repository, id *C.git_oid, path string) ([]byte, error) {
	var blob *C.git_blob
	if err := result("read registry record", C.git_blob_lookup(&blob, repo, id)); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer C.git_blob_free(blob)
	size := C.git_blob_rawsize(blob)
	if size > 32<<10 {
		return nil, fmt.Errorf("registry record %q exceeds 32 KiB", path)
	}
	return C.GoBytes(C.git_blob_rawcontent(blob), C.int(size)), nil
}

// FilesAtHead reads the committed, direct children of a registry directory.
// Metadata is always obtained from the immutable Git object database.
func FilesAtHead(root, dir string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	if dir != ".muh-disk/blobs" && dir != ".muh-disk/deleted" && dir != ".muh-disk/receipts" {
		return nil, fmt.Errorf("unknown registry directory %q", dir)
	}
	err := open(root, false, func(r *C.git_repository) error {
		var ref *C.git_reference
		code := C.git_repository_head(&ref, r)
		if code == C.GIT_EUNBORNBRANCH {
			return nil
		}
		if err := result("read HEAD", code); err != nil {
			return err
		}
		defer C.git_reference_free(ref)
		var commit *C.git_commit
		if err := result("read HEAD commit", C.git_commit_lookup(&commit, r, C.git_reference_target(ref))); err != nil {
			return err
		}
		defer C.git_commit_free(commit)
		var tree *C.git_tree
		if err := result("read HEAD tree", C.git_commit_tree(&tree, commit)); err != nil {
			return err
		}
		defer C.git_tree_free(tree)
		name := C.CString(dir)
		defer C.free(unsafe.Pointer(name))
		var child *C.git_tree_entry
		code = C.git_tree_entry_bypath(&child, tree, name)
		if code == C.GIT_ENOTFOUND {
			return nil
		}
		if err := result("open registry directory", code); err != nil {
			return err
		}
		defer C.git_tree_entry_free(child)
		var sub *C.git_tree
		if err := result("read registry tree", C.git_tree_lookup(&sub, r, C.git_tree_entry_id(child))); err != nil {
			return err
		}
		defer C.git_tree_free(sub)
		for i, n := C.size_t(0), C.git_tree_entrycount(sub); i < n; i++ {
			entry := C.git_tree_entry_byindex(sub, i)
			path := C.GoString(C.git_tree_entry_name(entry))
			if !filepath.IsLocal(path) || strings.ContainsAny(path, "/\\") || path == "." || C.git_tree_entry_filemode_raw(entry) != C.GIT_FILEMODE_BLOB {
				return fmt.Errorf("invalid registry entry %q", path)
			}
			raw, err := readRegistryBlob(r, C.git_tree_entry_id(entry), path)
			if err != nil {
				return err
			}
			files[path] = raw
		}
		return nil
	})
	return files, err
}

// ResetToPeer moves a clean local branch to the last fetched peer commit. The
// previous tip is retained at refs/muh-disk/recovery/<previous-commit-id>.
func ResetToPeer(root, peer string) error { return history(root, peer, false) }

// RebaseOntoPeer replays a clean branch's local-only, linear commits onto the
// fetched peer tip. A conflicting replay leaves the worktree and branch intact.
func RebaseOntoPeer(root, peer string) error { return history(root, peer, true) }

func history(root, peer string, rebase bool) error {
	if peer == "" {
		return errors.New("select a fetched peer")
	}
	return edit(root, func(r *C.git_repository) error {
		ref := C.CString(trackingRef(peer))
		defer C.free(unsafe.Pointer(ref))
		var mode C.int
		op := "reset to fetched peer"
		if rebase {
			mode = 1
			op = "rebase onto fetched peer"
		}
		return result(op, C.muh_history(r, ref, mode))
	})
}
