package gitstore

/*
#include <stdlib.h>
#include "gitstore.h"
*/
import "C"

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/UberDever/muh-disk/native/internal/metadataformat"
	"golang.org/x/sys/unix"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

func diffPaths(diff *C.git_diff, kind C.git_delta_t, fold bool) *PathSet {
	p := NewPathSet()
	p.fold = fold
	for i, n := C.size_t(0), C.git_diff_num_deltas(diff); i < n; i++ {
		d := C.git_diff_get_delta(diff, i)
		if d.status == kind {
			p.Add(C.GoString(d.new_file.path))
		}
	}
	return p
}

func checkLayout(root string, incoming *C.git_diff, removed, staged *PathSet) error {
	for i, n := C.size_t(0), C.git_diff_num_deltas(incoming); i < n; i++ {
		d := C.git_diff_get_delta(incoming, i)
		if d.status != C.GIT_DELTA_ADDED {
			continue
		}
		path := C.GoString(d.new_file.path)
		if staged.Overlaps(path) && !staged.Has(path) {
			return fmt.Errorf("incoming file %s overlaps a staged parent or child", path)
		}
		if !removed.dirs[removed.name(path)] {
			continue
		}
		// libgit2 defers replacing a tracked directory until its tracked children
		// have been removed. Detect anything that would still be in that directory
		// before libgit2 starts applying other changes to the worktree.
		err := filepath.WalkDir(filepath.Join(root, path), func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			// SAFE checkout inspects a file in place of the old directory.
			if rel == path && !d.IsDir() {
				return nil
			}
			if d.IsDir() && removed.dirs[removed.name(rel)] || !d.IsDir() && removed.Has(rel) {
				return nil
			}
			return fmt.Errorf("incoming file %s would replace local path %s", path, rel)
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// A file manager or transfer can preserve mtime when replacing equal-length
// contents. libgit2's SAFE checkout can then trust an unchanged index stat
// entry and overwrite an edit. Hash only tracked files checkout will touch.
func checkChangedBytes(r *C.git_repository, target *C.git_tree, root string, diff *C.git_diff, index *C.git_index, resolving bool) error {
	for i, n := C.size_t(0), C.git_diff_num_deltas(diff); i < n; i++ {
		d := C.git_diff_get_delta(diff, i)
		if d.old_file.mode != C.GIT_FILEMODE_BLOB && d.old_file.mode != C.GIT_FILEMODE_BLOB_EXECUTABLE {
			continue
		}
		path := C.GoString(d.old_file.path)
		if d.status == C.GIT_DELTA_DELETED && !strings.HasPrefix(path, ".muh-disk/") {
			pointer := muhGoHasPointer(r, target, d.old_file.path)
			if pointer < 0 {
				return result("read blob pointer", pointer)
			}
			if pointer != 0 {
				continue
			}
		}
		st, err := os.Lstat(filepath.Join(root, path))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("incoming change overlaps changed file type at %s", path)
		}
		var oid C.git_oid
		if err := result("verify worktree bytes at "+path, C.git_repository_hashfile(&oid, r, d.old_file.path, C.GIT_OBJECT_BLOB, d.old_file.path)); err != nil {
			return err
		}
		if C.git_oid_equal(&oid, &d.old_file.id) != 0 || C.git_oid_equal(&oid, &d.new_file.id) != 0 {
			continue
		}
		if resolving {
			entry := C.git_index_get_bypath(index, d.old_file.path, 0)
			if entry != nil && C.git_oid_equal(&oid, &entry.id) != 0 {
				continue
			}
		}
		return fmt.Errorf("incoming change overlaps local worktree edits at %s", path)
	}
	return nil
}

//export muhGoCheckWorktree
func muhGoCheckWorktree(r *C.git_repository, target *C.git_tree, incoming, pending *C.git_diff, index *C.git_index, resolving C.int) C.int {
	root := filepath.Clean(C.GoString(C.git_repository_workdir(r)))
	fold := C.git_index_caps(index)&C.GIT_INDEX_CAPABILITY_IGNORE_CASE != 0
	err := checkLayout(root, incoming, diffPaths(incoming, C.GIT_DELTA_DELETED, fold), diffPaths(pending, C.GIT_DELTA_ADDED, fold))
	if err == nil {
		err = checkChangedBytes(r, target, root, incoming, index, resolving != 0)
	}
	if err == nil {
		return 0
	}
	msg := C.CString(err.Error())
	defer C.free(unsafe.Pointer(msg))
	C.git_error_set_str(C.GIT_ERROR_CHECKOUT, msg)
	return C.GIT_ECONFLICT
}

//export muhGoMatchingFile
func muhGoMatchingFile(r *C.git_repository, incoming *C.git_diff_file, caps C.int) C.int {
	path := C.GoString(incoming.path)
	root := C.GoString(C.git_repository_workdir(r))
	exists, err := realFile(root, path)
	if err != nil || !exists {
		return 0
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return 0
	}
	defer dir.Close()
	f, err := dir.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return 0
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return 0
	}
	if caps&C.GIT_INDEX_CAPABILITY_NO_FILEMODE == 0 &&
		(st.Mode()&0100 != 0) != (incoming.mode == C.GIT_FILEMODE_BLOB_EXECUTABLE) {
		return 0
	}
	// Hash raw bytes from the open file using the repository's Git blob format.
	h := sha1.New()
	fmt.Fprintf(h, "blob %d%c", st.Size(), 0)
	n, err := io.Copy(h, f)
	if err == nil && n == st.Size() && bytes.Equal(h.Sum(nil), C.GoBytes(unsafe.Pointer(&incoming.id.id[0]), sha1.Size)) {
		return 1
	}
	return 0
}

//export muhGoHasPointer
func muhGoHasPointer(r *C.git_repository, tree *C.git_tree, name *C.char) C.int {
	path := C.GoString(name)
	pointer := C.CString(fmt.Sprintf(".muh-disk/blobs/%x.sexp", sha256.Sum256([]byte(path))))
	defer C.free(unsafe.Pointer(pointer))
	var entry *C.git_tree_entry
	rc := C.git_tree_entry_bypath(&entry, tree, pointer)
	if rc == C.GIT_ENOTFOUND {
		return 0
	}
	if rc < 0 {
		return rc
	}
	defer C.git_tree_entry_free(entry)
	var blob *C.git_blob
	if rc = C.git_blob_lookup(&blob, r, C.git_tree_entry_id(entry)); rc < 0 {
		return rc
	}
	defer C.git_blob_free(blob)
	size := C.git_blob_rawsize(blob)
	if size > 32*1024 {
		return -1
	}
	kind, fields, err := metadataformat.ParseRecord(unsafe.Slice((*byte)(C.git_blob_rawcontent(blob)), int(size)))
	if err != nil || kind != 'b' || string(fields[0].Bytes()) != path {
		return -1
	}
	return 1
}
