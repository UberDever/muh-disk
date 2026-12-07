package gitstore

/*
#include <stdlib.h>
#include "gitstore.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ErrNeedsReview indicates scheduled integration kept the full fetched peer
// tip for manual review. Uncontested additions may already be visible in HEAD.
var ErrNeedsReview = errors.New("peer changes need review")

// CatalogReplacement requires removal of the old registry entry in the same
// integration. Projecting the addition alone would leave both representations.
type CatalogReplacement struct{ Record, Path string }

func (e *CatalogReplacement) Error() string {
	return fmt.Sprintf("%s: catalog already contains %q", ErrNeedsReview, e.Path)
}
func (e *CatalogReplacement) Unwrap() error { return ErrNeedsReview }

// AdditionFilter checks a new peer path against local catalog rules. For
// registry entries, record contains their bounded contents. It is nil for
// ordinary files, including large inline Git blobs. Returning ErrNeedsReview
// declines a path with a reason while allowing other additions to proceed.
type AdditionFilter func(path string, record []byte) (bool, error)

// IntegrateScheduled performs a normal integration if possible. On conflict it
// projects newly added files only, preserving the local index and worktree.
func IntegrateScheduled(root, peer, tip string, src io.Reader, allow AdditionFilter) error {
	return integrate(root, peer, tip, src, true, allow)
}

func commonTree(r *C.git_repository, local, peer *C.git_commit) (*C.git_tree, error) {
	if local == nil {
		return nil, nil
	}
	var base C.git_oid
	ret := C.git_merge_base(&base, r, C.git_commit_id(local), C.git_commit_id(peer))
	if ret == C.GIT_ENOTFOUND {
		return nil, nil
	}
	if err := result("find merge base", ret); err != nil {
		return nil, err
	}
	var commit *C.git_commit
	if err := result("read merge base", C.git_commit_lookup(&commit, r, &base)); err != nil {
		return nil, err
	}
	defer C.git_commit_free(commit)
	var tree *C.git_tree
	ret = C.git_commit_tree(&tree, commit)
	return tree, result("read merge base tree", ret)
}

func peerRecord(r *C.git_repository, d *C.git_diff_delta, path string) ([]byte, error) {
	if !strings.HasPrefix(path, ".muh-disk/") {
		return nil, nil
	}
	var blob *C.git_blob
	if err := result("read peer record", C.git_blob_lookup(&blob, r, &d.new_file.id)); err != nil {
		return nil, err
	}
	defer C.git_blob_free(blob)
	size := C.git_blob_rawsize(blob)
	if size > 32*1024 {
		return nil, fmt.Errorf("oversized metadata at %s", path)
	}
	return C.GoBytes(C.git_blob_rawcontent(blob), C.int(size)), nil
}

func absentOnDisk(root, path string) (bool, error) {
	parts := strings.Split(path, "/")
	name := root
	for i, part := range parts {
		name = filepath.Join(name, part)
		info, err := os.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() || i == len(parts)-1 {
			return false, nil
		}
	}
	return false, nil
}

func scheduledIntegration(r *C.git_repository, ref, tip *C.char, allow AdditionFilter) error {
	var id C.git_oid
	if err := result("read peer id", C.git_oid_fromstr(&id, tip)); err != nil {
		return err
	}
	var local, peer *C.git_commit
	if err := result("read local commit", C.muh_head_commit(&local, r)); err != nil {
		return err
	}
	defer C.git_commit_free(local)
	if local != nil {
		if C.git_oid_equal(C.git_commit_id(local), &id) != 0 {
			return nil
		}
		ret := C.git_graph_descendant_of(r, C.git_commit_id(local), &id)
		if err := result("check peer ancestry", ret); err != nil {
			return err
		}
		if ret > 0 {
			return nil
		}
	}
	if err := result("read peer commit", C.git_commit_lookup(&peer, r, &id)); err != nil {
		return err
	}
	defer C.git_commit_free(peer)
	base, err := commonTree(r, local, peer)
	if err != nil {
		return err
	}
	defer C.git_tree_free(base)
	var remoteTree *C.git_tree
	if err := result("read peer tree", C.git_commit_tree(&remoteTree, peer)); err != nil {
		return err
	}
	defer C.git_tree_free(remoteTree)
	var diff *C.git_diff
	if err := result("find peer additions", C.git_diff_tree_to_tree(&diff, r, base, remoteTree, nil)); err != nil {
		return err
	}
	defer C.git_diff_free(diff)
	var projected *C.git_index
	if err := result("read local tree", C.muh_head_index(&projected, r)); err != nil {
		return err
	}
	defer C.git_index_free(projected)
	staged, err := indexOf(r)
	if err != nil {
		return err
	}
	defer C.git_index_free(staged)
	if C.git_index_has_conflicts(staged) != 0 {
		return fmt.Errorf("%w: resolve the existing Git index conflict first", ErrNeedsReview)
	}
	fold := C.git_index_caps(staged)&C.GIT_INDEX_CAPABILITY_IGNORE_CASE != 0
	committedPaths := indexPaths(projected, fold)
	stagedPaths := indexPaths(staged, fold)
	root := filepath.Clean(C.GoString(C.git_repository_workdir(r)))
	removals := make(map[string]bool)
	for i, n := C.size_t(0), C.git_diff_num_deltas(diff); i < n; i++ {
		d := C.git_diff_get_delta(diff, i)
		if d.status == C.GIT_DELTA_DELETED &&
			indexMatches(C.git_index_get_bypath(projected, d.old_file.path, 0), &d.old_file) &&
			indexMatches(C.git_index_get_bypath(staged, d.old_file.path, 0), &d.old_file) {
			removals[C.GoString(d.old_file.path)] = true
		}
	}
	var dispute error
	additions := 0
	for i, n := C.size_t(0), C.git_diff_num_deltas(diff); i < n; i++ {
		d := C.git_diff_get_delta(diff, i)
		if d.status != C.GIT_DELTA_ADDED {
			continue
		}
		path := C.GoString(d.new_file.path)
		entry := C.git_index_get_bypath(projected, d.new_file.path, 0)
		if indexMatches(entry, &d.new_file) {
			continue
		}
		if allow != nil {
			raw, err := peerRecord(r, d, path)
			if err != nil {
				return err
			}
			ok, err := allow(path, raw)
			if err != nil && !errors.Is(err, ErrNeedsReview) {
				return err
			}
			var replacement *CatalogReplacement
			if errors.As(err, &replacement) && removals[replacement.Record] {
				// Full SAFE checkout verifies any file already at the incoming path.
				continue
			}
			if !ok || err != nil {
				if dispute == nil {
					if err != nil {
						dispute = err
					} else {
						dispute = fmt.Errorf("%w: peer path %s overlaps local catalog or worktree content", ErrNeedsReview, path)
					}
				}
				continue
			}
		}
		if strings.HasPrefix(path, ".muh-disk/deleted/") {
			continue
		}
		// Trees that disagree about a file's type and staged or local filesystem
		// entries all stay intact; a manual merge can visit these paths later.
		if committedPaths.Overlaps(path) || stagedPaths.Overlaps(path) {
			continue
		}
		missing, err := absentOnDisk(root, path)
		if err != nil {
			return err
		}
		if !missing && (strings.HasPrefix(path, ".muh-disk/") || muhGoMatchingFile(r, &d.new_file, C.git_index_caps(staged)) == 0) {
			continue
		}
		var addition C.git_index_entry
		addition.path = d.new_file.path
		addition.id = d.new_file.id
		addition.mode = C.uint32_t(d.new_file.mode)
		if err := result("project "+path, C.git_index_add(projected, &addition)); err != nil {
			return err
		}
		committedPaths.Add(path)
		additions++
	}
	if dispute == nil {
		err := result("integrate peer", C.muh_integrate(r, ref, 0))
		if !errors.Is(err, ErrConflict) {
			return err
		}
		dispute = fmt.Errorf("%w: %s", ErrNeedsReview, err)
	}
	if additions != 0 {
		if err := result("integrate peer additions", C.muh_project(r, local, peer, projected)); err != nil {
			if errors.Is(err, ErrConflict) {
				return fmt.Errorf("%w: %s", ErrNeedsReview, err)
			}
			return err
		}
	}
	return dispute
}

func indexMatches(entry *C.git_index_entry, file *C.git_diff_file) bool {
	return entry != nil && entry.mode == C.uint32_t(file.mode) && C.git_oid_equal(&entry.id, &file.id) != 0
}
