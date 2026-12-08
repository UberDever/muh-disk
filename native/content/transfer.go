package content

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/UberDever/muh-disk/native/internal/atomicfile"
	"golang.org/x/sys/unix"
)

// Cache completed blocks under the requesting job's path and revision. The
// transfer remains resumable without turning its incoming bytes into an
// independently retained copy or making partial downloads available to peers.
func (n *Node) transferCache(jobPath, key string) (diskBlocks, error) {
	if jobPath == "" || !ValidCID(key) {
		return "", errors.New("transfer needs a path and valid CID")
	}
	root := filepath.Join(filepath.Dir(n.staging), "transfers")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("transfer cache must be a directory")
	}
	hash := sha256.Sum256([]byte(jobPath + "\x00" + key))
	return diskBlocks(filepath.Join(root, hex.EncodeToString(hash[:]))), nil
}

func lockTransfer(ctx context.Context, cache diskBlocks) (*net.UnixConn, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lock, err := lockBuild(string(cache))
		if !errors.Is(err, unix.EADDRINUSE) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// WriteTransfer leaves already verified blocks on disk if the writer, caller
// or network is interrupted. DropTransfer is safe after the file has been
// published and the selected retention policy has been durably recorded.
func (n *Node) WriteTransfer(ctx context.Context, jobPath, key string, w io.Writer, peers []Peer) error {
	cache, err := n.transferCache(jobPath, key)
	if err != nil {
		return err
	}
	lock, err := lockTransfer(ctx, cache)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = os.MkdirAll(string(cache), 0700); err != nil {
		return err
	}
	info, err := os.Lstat(string(cache))
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("invalid job cache")
	}
	return n.writeWithCache(ctx, key, w, peers, cache)
}

func (n *Node) DropTransfer(ctx context.Context, jobPath, key string) error {
	cache, err := n.transferCache(jobPath, key)
	if err != nil {
		return err
	}
	lock, err := lockTransfer(ctx, cache)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = os.RemoveAll(string(cache)); err != nil {
		return err
	}
	return atomicfile.SyncDir(filepath.Dir(string(cache)))
}
