//go:build !unix

package replica

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
)

func openWorkDir(root *os.Root, dir string) (*os.File, error) {
	if !fs.ValidPath(dir) || strings.ContainsAny(dir, "\\\x00") {
		return nil, &os.PathError{Op: "open", Path: dir, Err: fs.ErrInvalid}
	}
	for d := dir; d != "."; d = path.Dir(d) {
		info, err := root.Lstat(d)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, &os.PathError{Op: "open", Path: d, Err: errFileType}
		}
	}
	return root.Open(dir)
}

func rmdirWorkFolder(root *os.Root, dir string) error {
	// Shared folders are supported on Android and the Unix test host. A
	// generic os.Root.Remove could unlink a concurrent replacement file.
	return &os.PathError{Op: "rmdir", Path: dir, Err: errors.ErrUnsupported}
}

func (s *reviewScan) openSibling(root *os.Root, p string) (*os.File, error) {
	return openRegularPortable(root, p)
}

func (s *reviewScan) checkSibling(root *os.Root, p string, size int64) error {
	f, err := openRegularPortable(root, p)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != size {
		return fs.ErrInvalid
	}
	return nil
}

func openRegularPortable(root *os.Root, p string) (*os.File, error) {
	if !safePath(p) {
		return nil, fmt.Errorf("invalid file path %q", p)
	}
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		info, err := root.Lstat(d)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s: %w", d, errFileType)
		}
	}
	st, err := root.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", p, errFileType)
	}
	return root.Open(p)
}
