package disk

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"
)

// On Android emulated storage, flock can return ENOSYS. Binding an abstract
// Unix datagram socket gives processes on the phone exclusive ownership of the
// canonical lock path until close or process exit, without a second lock file.
func sharedStorageLock(path string, wait bool) (func(), error) {
	addr := net.UnixAddr{Name: fmt.Sprintf("@muh-disk-%x", sha256.Sum256([]byte(path))), Net: "unixgram"}
	for {
		socket, err := net.ListenUnixgram("unixgram", &addr)
		if err == nil {
			return func() { socket.Close() }, nil
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if !wait {
			return nil, fmt.Errorf("%s is busy: %w", path, syscall.EWOULDBLOCK)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
