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

// Reuse one pinned parent across sibling reads. Never follow a replacement
// symlink or block on a FIFO that appeared after directory enumeration.
func (s *reviewScan) pinParent(root *os.Root, p string) error {
	if !safePath(p) {
		return fs.ErrInvalid
	}
	dir := path.Dir(p)
	if s.parent == nil || s.dir != dir {
		s.closeParent()
		parent, err := openWorkDir(root, dir)
		if err != nil {
			return err
		}
		s.parent, s.dir = parent, dir
	}
	return nil
}

func (s *reviewScan) checkSibling(root *os.Root, p string, size int64) error {
	if err := s.pinParent(root, p); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := unix.Fstatat(int(s.parent.Fd()), path.Base(p), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size != size {
		return fs.ErrInvalid
	}
	return nil
}

func (s *reviewScan) openSibling(root *os.Root, p string) (*os.File, error) {
	if err := s.pinParent(root, p); err != nil {
		return nil, err
	}
	fd, err := unix.Openat(int(s.parent.Fd()), path.Base(p), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	f := os.NewFile(uintptr(fd), p)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		if err == nil {
			err = &os.PathError{Op: "open", Path: p, Err: errFileType}
		}
		return nil, err
	}
	return f, nil
}
