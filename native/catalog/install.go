package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"

	"github.com/UberDever/muh-disk/native/content"
	"golang.org/x/sys/unix"
)

// ErrDestinationOccupied identifies a local collision which needs a user's decision.
var ErrDestinationOccupied = errors.New("already exists with different contents; move it before retrying")

const baselines = ".git/muh-disk-native/catalog/local"

func remember(root string, b Blob) error {
	return putRecord(root, path.Join(baselines, key(b.Path)), []byte(b.CID))
}

func unchanged(f, d *os.File, name string, before fileID) error {
	after, err := identify(f)
	if err != nil {
		return err
	}
	same, err := nameIs(d, name, before)
	if err != nil {
		return err
	}
	if !same || before != after {
		return errors.New("file changed during verification")
	}
	return nil
}

func checkExisting(ctx context.Context, d *os.File, name string, b Blob) error {
	f, err := openRegular(d, name)
	if err != nil {
		return err
	}
	defer f.Close()
	before, err := identify(f)
	if err != nil {
		return err
	}
	if before.Size == b.Size {
		cid, err := content.Hash(ctx, f)
		if err != nil {
			return err
		}
		if cid == b.CID {
			return unchanged(f, d, name, before)
		}
	}
	return fmt.Errorf("%q %w", b.Path, ErrDestinationOccupied)
}

// HasWorktreeCopy verifies that the exact delivery bytes still exist at their
// worktree path before a user discards an unacknowledged archive.
func HasWorktreeCopy(ctx context.Context, root string, b Blob) (bool, error) {
	if !b.valid() {
		return false, errors.New("invalid blob")
	}
	d, err := openDir(root, path.Dir(b.Path), false)
	if err == nil {
		defer d.Close()
		err = checkExisting(ctx, d, path.Base(b.Path), b)
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) ||
		errors.Is(err, errNotRegular) || errors.Is(err, ErrDestinationOccupied) {
		return false, nil
	}
	return err == nil, err
}

// renameat2 is supported on Android shared storage where hardlinks may be
// unavailable. Both publication methods are atomic and refuse an existing name.
func publish(d *os.File, from, to string) error {
	fd := int(d.Fd())
	err := unix.Renameat2(fd, from, fd, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		return unix.Linkat(fd, from, fd, to, 0)
	}
	return err
}

type boundedWriter struct {
	w         io.Writer
	remaining int64
	total     int64
	progress  func(string, int64)
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errors.New("blob exceeds its declared size")
	}
	n, err := w.w.Write(p)
	w.remaining -= int64(n)
	if n > 0 {
		w.progress("receiving", w.total-w.remaining)
	}
	return n, err
}

// Install downloads and publishes verified bytes. Retention and permission to ACK
// are decided after installation using the latest repository policy.
func Install(ctx context.Context, root string, b Blob, n *content.Node, peers []content.Peer) error {
	return InstallWithProgress(ctx, root, b, n, peers, nil)
}

// InstallWithProgress reports bytes assembled in the destination, including
// blocks reused on retry. Completed bytes are still verified before publication.
func InstallWithProgress(ctx context.Context, root string, b Blob, n *content.Node, peers []content.Peer, progress func(string, int64)) error {
	_, err := InstallCounted(ctx, root, b, n, peers, progress)
	return err
}

// InstallCounted reports whether this call published verified bytes to a new
// destination. An already matching file needs no content store or network.
func InstallCounted(ctx context.Context, root string, b Blob, n *content.Node, peers []content.Peer, progress func(string, int64)) (bool, error) {
	if !b.valid() {
		return false, errors.New("invalid blob")
	}
	if progress == nil {
		progress = func(string, int64) {}
	}
	progress("checking", 0)
	d, err := openDir(root, path.Dir(b.Path), true)
	if err != nil {
		return false, err
	}
	defer d.Close()
	name := path.Base(b.Path)
	originMu.Lock()
	if err = restoreForPull(root, d, b); err != nil {
		originMu.Unlock()
		return false, err
	}
	err = checkExisting(ctx, d, name, b)
	originMu.Unlock()
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	tmp, err := tempFile(d)
	if err != nil {
		return false, err
	}
	defer tmp.Close()
	defer unix.Unlinkat(int(d.Fd()), tmp.Name(), 0)
	dst := boundedWriter{w: tmp, total: b.Size, remaining: b.Size, progress: progress}
	if n == nil {
		return false, errors.New("missing content store")
	}
	progress("receiving", 0)
	if err := n.WriteTransfer(ctx, b.Path, b.CID, &dst, peers); err != nil {
		return false, err
	}
	if dst.remaining != 0 {
		return false, errors.New("received blob has wrong size")
	}
	progress("verifying", b.Size)
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	cid, err := content.Hash(ctx, tmp)
	if err != nil {
		return false, err
	}
	if cid != b.CID {
		return false, errors.New("received blob has wrong CID")
	}
	if err := tmp.Sync(); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	originMu.Lock()
	defer originMu.Unlock()
	if err = restoreForPull(root, d, b); err != nil {
		return false, err
	}
	err = publish(d, tmp.Name(), name)
	created := err == nil
	if errors.Is(err, os.ErrExist) {
		err = checkExisting(ctx, d, name, b)
	}
	if err != nil {
		return false, err
	}
	return created, d.Sync()
}

// VerifyAndInstall is the durable, TTL-disabled convenience operation.
func VerifyAndInstall(ctx context.Context, root string, b Blob, n *content.Node, peers []content.Peer) error {
	if err := Install(ctx, root, b, n, peers); err != nil {
		return err
	}
	if n == nil {
		yes, err := wasReceived(root, b)
		if err != nil {
			return err
		}
		if yes {
			return nil
		}
		return errors.New("missing content store for a new receipt")
	}
	_, err := FinalizePull(ctx, root, b, n, n.ID(), 0)
	return err
}
