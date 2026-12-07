package gitstore

/*
#include "gitstore.h"
*/
import "C"

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// A zero-stat entry (e.g. after a merge) and an entry as recent as the
// index write cannot vouch for the current bytes. The device and clock come
// from the caller's check that same-length writes change filesystem ctime.
func indexedStatMatches(entry *C.git_index_entry, st *unix.Stat_t, device uint64, cutoff int64) bool {
	if device == 0 || uint64(st.Dev) != device || st.Ctim.Nano() >= cutoff || st.Mtim.Nano() >= cutoff || st.Ctim.Nsec == 0 {
		return false
	}
	// Git writes the filesystem device number. libgit2 records rdev, which
	// is zero for a regular file. Both store the low 32 bits of the inode.
	return (entry.dev == 0 || uint32(entry.dev) == uint32(st.Dev)) &&
		st.Size == int64(entry.file_size) && st.Ino != 0 && uint32(st.Ino) == uint32(entry.ino) &&
		st.Uid == uint32(entry.uid) && st.Gid == uint32(entry.gid) &&
		st.Ctim.Sec == int64(entry.ctime.seconds) && st.Ctim.Nsec == int64(entry.ctime.nanoseconds) &&
		st.Mtim.Sec == int64(entry.mtime.seconds) && st.Mtim.Nsec == int64(entry.mtime.nanoseconds)
}

// CleanIndexPaths returns ordinary files and registry pointers already represented
// by the current index. A path absent from the result needs normal staging checks.
func CleanIndexPaths(root string, device uint64, clock int64) (map[string]bool, error) {
	if device == 0 {
		return nil, nil
	}
	clean := map[string]bool{}
	err := open(root, false, func(repo *C.git_repository) error {
		return examineTracked(repo, root, device, clock, nil, clean, nil)
	})
	return clean, err
}

// ReviewTracked compares index entries with HEAD and visible ordinary files.
// On filesystems whose metadata cannot identify an edit we check the Git blob.
func ReviewTracked(root string, device uint64, clock int64, local map[string]bool) (map[string]string, error) {
	changed := map[string]string{}
	err := open(root, false, func(repo *C.git_repository) error {
		return examineTracked(repo, root, device, clock, local, nil, changed)
	})
	return changed, err
}

func examineTracked(repo *C.git_repository, root string, device uint64, clock int64, local map[string]bool, clean map[string]bool, changed map[string]string) error {
	index, err := indexOf(repo)
	if err != nil {
		return err
	}
	defer C.git_index_free(index)
	if changed != nil {
		if err := readStatus(repo, C.GIT_STATUS_SHOW_INDEX_ONLY, changed); err != nil {
			return err
		}
	}
	info, err := os.Stat(C.GoString(C.git_index_path(index)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cutoff := min(info.ModTime().UnixNano(), clock)
	noFilemode := C.git_index_caps(index)&C.GIT_INDEX_CAPABILITY_NO_FILEMODE != 0
	for i, n := C.size_t(0), C.git_index_entrycount(index); i < n; i++ {
		entry := C.git_index_get_byindex(index, i)
		if entry.mode != C.GIT_FILEMODE_BLOB && entry.mode != C.GIT_FILEMODE_BLOB_EXECUTABLE || C.git_index_entry_stage(entry) != 0 {
			continue
		}
		name := C.GoString(entry.path)
		if (changed != nil && (!local[name] || changed[name] != "")) || (strings.HasPrefix(name, ".muh-disk/") && !strings.HasPrefix(name, ".muh-disk/blobs/")) {
			continue
		}
		if err := validPath(name); err != nil {
			return err
		}
		var st unix.Stat_t
		if err := unix.Lstat(filepath.Join(root, name), &st); err != nil {
			if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) {
				continue
			}
			return err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG || (!noFilemode && (st.Mode&0100 != 0) != (entry.mode == C.GIT_FILEMODE_BLOB_EXECUTABLE)) {
			if changed != nil {
				changed[name] = "modified"
			}
			continue
		}
		if indexedStatMatches(entry, &st, device, cutoff) {
			if clean != nil {
				clean[name] = true
			}
			continue
		}
		if changed != nil {
			exists, err := realFile(root, name)
			if err != nil {
				return err
			}
			if !exists {
				continue
			}
			var oid C.git_oid
			if err := result("verify worktree bytes at "+name, C.git_repository_hashfile(&oid, repo, entry.path, C.GIT_OBJECT_BLOB, entry.path)); err != nil {
				return err
			}
			if C.git_oid_equal(&oid, &entry.id) == 0 {
				changed[name] = "modified"
			}
		}
	}
	return nil
}
