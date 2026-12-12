package replica

import (
	"errors"
	"os"
	"syscall"
)

// Emulated storage can reject both RENAME_NOREPLACE and hard links.
// Reserve the name exclusively, then publish the complete sibling by rename.
func publishSharedFile(dir *os.Root, from, to string) error {
	err := renameExclusive(dir, from, to)
	if !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.EACCES) && !errors.Is(err, syscall.EOPNOTSUPP) {
		return err
	}
	f, err := dir.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	owned := func() bool {
		now, err := dir.Lstat(to)
		return err == nil && sameRegularFile(st, now) && now.Size() == 0
	}
	if !owned() {
		return errCheckoutChanged
	}
	if err := dir.Rename(from, to); err != nil {
		if owned() {
			dir.Remove(to)
		}
		return err
	}
	return nil
}
