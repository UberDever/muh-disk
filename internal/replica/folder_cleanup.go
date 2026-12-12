package replica

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

func workFolderPath(dir string) bool {
	if !safePath(dir) {
		return false
	}
	for part := range strings.SplitSeq(dir, "/") {
		if skipDir(part) {
			return false
		}
	}
	return true
}

func removeEmptyDir(root *os.Root, dir string) error {
	if !workFolderPath(dir) {
		return &os.PathError{Op: "rmdir", Path: dir, Err: fs.ErrInvalid}
	}
	return rmdirWorkFolder(root, dir)
}

// Cleanup after a file deletion is best effort. A remaining entry (including
// a hidden file, symlink, or active download) keeps every directory above it.
func pruneEmptyParents(root *os.Root, dir string) {
	for dir != "." && dir != "" {
		if err := removeEmptyDir(root, dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			break
		}
		dir = path.Dir(dir)
	}
}

// DeleteEmptyFolders uses the directory names captured for the selected menu.
// Never scan for new children or remove file entries when the action runs.
func (r *Repo) DeleteEmptyFolders(contents *FolderContents) error {
	if contents == nil || len(contents.directories) == 0 {
		return errors.New("choose a repository folder")
	}
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	selected := contents.directories[0]
	removed := 0
	defer func() {
		if removed > 0 {
			r.revision.Add(1)
			r.event("done", fmt.Sprintf("Deleted empty folders · %s (%d)", selected, removed))
		}
	}()
	for i := len(contents.directories) - 1; i >= 0; i-- {
		dir := contents.directories[i]
		err := removeEmptyDir(root, dir)
		switch {
		case err == nil:
			removed++
			if dir == selected {
				pruneEmptyParents(root, path.Dir(selected))
			}
		case errors.Is(err, fs.ErrNotExist):
			// A selected file deletion may already have pruned this directory.
		case errors.Is(err, syscall.ENOTEMPTY), errors.Is(err, fs.ErrExist), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.ELOOP):
			if dir == selected && len(contents.Files) == 0 {
				r.event("info", "Kept folder with local contents · "+dir)
			}
		default:
			return err
		}
	}
	return nil
}
