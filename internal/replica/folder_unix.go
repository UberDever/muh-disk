//go:build unix

package replica

import (
	"io/fs"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

// Pin each directory without following a symlink introduced by another app.
func openWorkDir(root *os.Root, dir string) (*os.File, error) {
	if !fs.ValidPath(dir) || strings.ContainsAny(dir, "\\\x00") {
		return nil, &os.PathError{Op: "open", Path: dir, Err: fs.ErrInvalid}
	}
	parent, err := root.Open(".")
	if err != nil || dir == "." {
		return parent, err
	}
	for part := range strings.SplitSeq(dir, "/") {
		name := path.Join(parent.Name(), part)
		fd, err := unix.Openat(int(parent.Fd()), part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		parent.Close()
		if err != nil {
			return nil, &os.PathError{Op: "open", Path: dir, Err: err}
		}
		parent = os.NewFile(uintptr(fd), name)
	}
	return parent, nil
}

func rmdirWorkFolder(root *os.Root, dir string) error {
	parent, err := openWorkDir(root, path.Dir(dir))
	if err != nil {
		return err
	}
	defer parent.Close()
	// The kernel verifies both directory type and emptiness at removal.
	if err := unix.Unlinkat(int(parent.Fd()), path.Base(dir), unix.AT_REMOVEDIR); err != nil {
		return &os.PathError{Op: "rmdir", Path: dir, Err: err}
	}
	return nil
}
