// Package mobile is the gomobile API used by the Android host.
package mobile

import (
	"errors"
	"os"

	"github.com/UberDever/muh-disk/blob"
)

// PointerForFD takes ownership of a detached Android file descriptor and closes it.
func PointerForFD(fd int) (string, error) {
	if fd < 0 {
		return "", errors.New("invalid file descriptor")
	}
	file := os.NewFile(uintptr(fd), "selected document")
	if file == nil {
		return "", errors.New("cannot open file descriptor")
	}
	defer file.Close()
	return blob.Pointer(file)
}
