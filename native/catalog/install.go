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

const baselines = ".git/muh-disk-native/catalog/local"

func remember(root string, b Blob) error {
	return putRecord(root, path.Join(baselines, key(b.Path)), []byte(b.CID))
}

func checkExisting(ctx context.Context, d *os.File, name string, b Blob) error {
	f, err := openRegular(d, name)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() == b.Size {
		cid, err := content.Hash(ctx, f)
		if err != nil {
			return err
		}
		if cid == b.CID {
			return nil
		}
	}
	return fmt.Errorf("%q already exists with different contents; move it before retrying", b.Path)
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
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errors.New("blob exceeds its declared size")
	}
	n, err := w.w.Write(p)
	w.remaining -= int64(n)
	return n, err
}

func VerifyAndInstall(ctx context.Context, root string, b Blob, n *content.Node, peers []content.Peer) error {
	if !b.valid() {
		return errors.New("invalid blob")
	}
	d, err := openDir(root, path.Dir(b.Path), true)
	if err != nil {
		return err
	}
	defer d.Close()
	name := path.Base(b.Path)
	err = checkExisting(ctx, d, name, b)
	if err == nil {
		return remember(root, b)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := tempFile(d)
	if err != nil {
		return err
	}
	defer tmp.Close()
	defer unix.Unlinkat(int(d.Fd()), tmp.Name(), 0)
	dst := boundedWriter{tmp, b.Size}
	if err := n.Write(ctx, b.CID, &dst, peers); err != nil {
		return err
	}
	if dst.remaining != 0 {
		return errors.New("received blob has wrong size")
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	cid, err := content.Hash(ctx, tmp)
	if err != nil {
		return err
	}
	if cid != b.CID {
		return errors.New("received blob has wrong CID")
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err = publish(d, tmp.Name(), name)
	if errors.Is(err, os.ErrExist) {
		err = checkExisting(ctx, d, name, b)
	}
	if err != nil {
		return err
	}
	if err = d.Sync(); err != nil {
		return err
	}
	return remember(root, b)
}
