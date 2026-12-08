package catalog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"github.com/UberDever/muh-disk/native/content"
)

// Durable promises survive later policy changes. Old releases stored receipt
// commits before the local custody marker existed.
func promised(root, self string, b Blob) (bool, error) {
	yes, err := wasReceived(root, b)
	if err != nil || yes {
		return yes, err
	}
	s, err := readOrigin(root, b)
	if err == nil && s.Pulled {
		return true, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	receipts, err := Receipts(root)
	if err != nil {
		return false, err
	}
	for _, r := range receipts {
		if r.Device == self && r.Blob == b {
			return true, nil
		}
	}
	return false, nil
}

// FinalizePull runs under the engine's repository lock after Install. The
// caller writes an ACK only when permitted by the policy at finalization.
func FinalizePull(ctx context.Context, root string, b Blob, n *content.Node, self string, ttl time.Duration) (bool, error) {
	if !b.valid() || n == nil || !validDevice(self) || ttl < time.Duration(-1) {
		return false, errors.New("invalid pull finalization")
	}
	originMu.Lock()
	defer originMu.Unlock()
	d, err := openDir(root, path.Dir(b.Path), false)
	if err != nil {
		return false, err
	}
	defer d.Close()
	if err = restoreForPull(root, d, b); err != nil {
		return false, err
	}
	name := path.Base(b.Path)
	f, err := openRegular(d, name)
	if err != nil {
		return false, err
	}
	defer f.Close()
	id, err := identify(f)
	if err != nil {
		return false, err
	}
	if id.Size != b.Size {
		return false, fmt.Errorf("%q changed after download", b.Path)
	}
	durable := ttl == 0
	if !durable {
		durable, err = promised(root, self, b)
		if err != nil {
			return false, err
		}
	}
	if durable {
		// ACKed files keep independent, publishable blocks. Their existence
		// must never depend on an outgoing CAR surviving a separate ACK.
		cid, err := n.Add(ctx, f)
		if err != nil {
			return false, err
		}
		if cid != b.CID {
			return false, fmt.Errorf("%q changed after download", b.Path)
		}
		if err = unchanged(f, d, name, id); err != nil {
			return false, err
		}
		if err = forgetOriginal(root, b); err != nil {
			return false, err
		}
	} else {
		if err = finalizeTemporary(ctx, root, b, n, f, d, id); err != nil {
			return false, err
		}
	}
	if err = remember(root, b); err != nil {
		return false, err
	}
	if err = n.DropTransfer(ctx, b.Path, b.CID); err != nil {
		return false, err
	}
	return ttl == 0, nil
}

func finalizeTemporary(ctx context.Context, root string, b Blob, n *content.Node, f, d *os.File, id fileID) error {
	s, err := readOrigin(root, b)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if s.Pulled {
		return errors.New("missing custody marker for a protected local version")
	}
	same := exists && s.ExpiredAt.IsZero() && id.Dev == s.Original.Dev && id.Ino == s.Original.Ino
	// A repeated pull of an already delivered generation cannot re-pin its
	// archive just because the user retried the same download.
	has, err := n.HasStage(b.CID)
	if err != nil {
		return err
	}
	if same && (has || !s.Retained()) {
		cid, err := content.Hash(ctx, f)
		if err != nil {
			return err
		}
		if cid != b.CID {
			return fmt.Errorf("%q changed after download", b.Path)
		}
	} else {
		if err = n.StageExpected(ctx, b.CID, f); err != nil {
			return err
		}
	}
	if err = unchanged(f, d, path.Base(b.Path), id); err != nil {
		return err
	}
	if !same {
		s = originState{LocalFile: LocalFile{Blob: b, StagedAt: time.Now().UTC()}}
	}
	s.Original = id
	return saveOrigin(root, s)
}
