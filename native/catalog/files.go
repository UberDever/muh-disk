// Package catalog stores blob pointers and per-device receipts in the Git worktree.
package catalog

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

const tempPrefix = ".muh-disk-part-"

func safePath(p string) bool {
	if p == "" || p == "." || p != path.Clean(p) || path.IsAbs(p) || strings.ContainsAny(p, "\x00\\") {
		return false
	}
	for _, s := range strings.Split(strings.ToLower(p), "/") {
		if s == ".." || s == ".git" || s == ".muh-disk" || strings.HasPrefix(s, tempPrefix) {
			return false
		}
	}
	return true
}

// Keep the parent directory open throughout publication. A symlink in any
// component (including one pointing into .git) must never be followed.
func openDir(root, relative string, create bool) (*os.File, error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if relative == "." || relative == "" {
		return os.NewFile(uintptr(fd), root), nil
	}
	for _, part := range strings.Split(relative, "/") {
		if part == "" || part == "." || part == ".." {
			unix.Close(fd)
			return nil, fmt.Errorf("invalid directory %q", relative)
		}
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_DIRECTORY | unix.O_CLOEXEC
		next, e := unix.Openat(fd, part, flags, 0)
		if errors.Is(e, unix.ENOENT) && create {
			e = unix.Mkdirat(fd, part, 0700)
			if e == nil || errors.Is(e, unix.EEXIST) {
				next, e = unix.Openat(fd, part, flags, 0)
			}
		}
		unix.Close(fd)
		if e != nil {
			return nil, fmt.Errorf("open directory %q: %w", relative, e)
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), relative), nil
}

var errNotRegular = errors.New("is not a regular file")

func openRegular(dir *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		if err == nil {
			err = fmt.Errorf("%q %w", name, errNotRegular)
		}
		return nil, err
	}
	return f, nil
}

func tempFile(dir *os.File) (*os.File, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	name := tempPrefix + hex.EncodeToString(b[:])
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_CREAT|unix.O_EXCL|unix.O_RDWR|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func readRecord(root, p string) ([]byte, error) {
	d, err := openDir(root, path.Dir(p), false)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return readRecordAt(d, path.Base(p))
}

func readRecordAt(d *os.File, name string) ([]byte, error) {
	f, err := openRegular(d, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 32 * 1024
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if len(raw) > limit {
		return nil, fmt.Errorf("metadata exceeds size limit at %q", path.Join(d.Name(), name))
	}
	return raw, err
}

func putRecord(root, p string, data []byte) error {
	current, err := readRecord(root, p)
	if err == nil && bytes.Equal(current, data) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeRecord(root, p, data, true)
}

// A scheduled or reviewed intent must never replace a concurrent user's copy.
func createRecord(root, p string, data []byte) error { return writeRecord(root, p, data, false) }

func writeRecord(root, p string, data []byte, replace bool) error {
	d, err := openDir(root, path.Dir(p), true)
	if err != nil {
		return err
	}
	defer d.Close()
	f, err := tempFile(d)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(int(d.Fd()), f.Name(), 0)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if replace {
		err = unix.Renameat(int(d.Fd()), f.Name(), int(d.Fd()), path.Base(p))
	} else {
		err = publish(d, f.Name(), path.Base(p))
	}
	if err != nil {
		return err
	}
	return d.Sync()
}

func removeRecord(root, p string) error {
	d, err := openDir(root, path.Dir(p), false)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := unix.Unlinkat(int(d.Fd()), path.Base(p), 0); err != nil {
		return err
	}
	return d.Sync()
}
