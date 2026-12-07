package disk

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func installDelivery(dir *os.Root, staged, dest string) error {
	d, e := dir.Open(".")
	if e != nil {
		return e
	}
	defer d.Close()
	fd := int(d.Fd())
	e = unix.Renameat2(fd, staged, fd, dest, unix.RENAME_NOREPLACE)
	if errors.Is(e, unix.ENOSYS) || errors.Is(e, unix.EINVAL) || errors.Is(e, unix.EOPNOTSUPP) {
		return dir.Link(staged, dest)
	}
	return e
}
