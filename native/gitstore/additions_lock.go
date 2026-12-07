package gitstore

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// A normal Git process honors index.lock. A kernel-owned abstract socket
// distinguishes an interrupted scheduler's own lock from a live Git writer's
// lock, including on Android shared storage without advisory file locks.
func lockAdditionIndex(gitdir string) (func(), error) {
	id := fmt.Sprintf("muh-disk-index-%x", sha256.Sum256([]byte(gitdir)))
	owner, err := net.Listen("unix", "@"+id)
	if err != nil {
		return nil, fmt.Errorf("acquire scheduled index ownership: %w", err)
	}
	lock := filepath.Join(gitdir, "index.lock")
	marker := []byte(id + "\n")
	err = claimIndexLock(gitdir, lock, marker)
	if err != nil {
		owner.Close()
		return nil, err
	}
	return func() { os.Remove(lock); owner.Close() }, nil
}

func claimIndexLock(gitdir, lock string, marker []byte) error {
	// Never remove Git's own lock. We can reclaim an identical private marker
	// only after acquiring the matching per-repository kernel socket.
	f, err := os.Open(lock)
	if err == nil {
		data, readErr := io.ReadAll(io.LimitReader(f, int64(len(marker)+1)))
		f.Close()
		if readErr != nil {
			return readErr
		}
		if !bytes.Equal(data, marker) {
			return errors.New("Git index is locked by another writer")
		}
		if err = os.Remove(lock); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err = os.CreateTemp(gitdir, ".muh-index-owner-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(marker); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	err = unix.Renameat2(unix.AT_FDCWD, f.Name(), unix.AT_FDCWD, lock, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) {
		err = os.Link(f.Name(), lock)
	}
	return err
}

func copyIndex(src, dst string) error {
	f, err := os.Open(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, st.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, f)
	return errors.Join(err, out.Close())
}
