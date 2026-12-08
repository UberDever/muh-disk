package catalog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"golang.org/x/sys/unix"
)

func nameIs(d *os.File, name string, id fileID) (bool, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(int(d.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return false, err
	}
	return st.Mode&unix.S_IFMT == unix.S_IFREG && uint64(st.Dev) == id.Dev && uint64(st.Ino) == id.Ino, nil
}

func currentOriginal(root string, s originState) (bool, error) {
	if s.Original.Ino == 0 || s.Pulled || !s.ExpiredAt.IsZero() {
		return false, nil
	}
	if !s.Moving.IsZero() {
		return true, nil
	}
	d, err := openDir(root, path.Dir(s.Path), false)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer d.Close()
	ok, err := nameIs(d, path.Base(s.Path), s.Original)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !ok {
		return false, err
	}
	f, err := openRegular(d, path.Base(s.Path))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ELOOP) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	id, err := identify(f)
	return id == s.Original, err
}

// IsOriginal provides a cheap eligibility check before verifying a retained
// archive. Expire repeats validation under the repository's origin lock.
func IsOriginal(root string, b Blob) (bool, error) {
	originMu.Lock()
	defer originMu.Unlock()
	s, err := readOrigin(root, b)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return currentOriginal(root, s)
}

func qname(b Blob) string              { return key(b.Path, b.CID) }
func syncMove(from, to *os.File) error { return errors.Join(from.Sync(), to.Sync()) }

func finishExpired(root string, s *originState) error {
	s.ExpiredAt = s.Moving
	s.Moving = time.Time{}
	s.Verified = false
	s.Quiescent = fileID{}
	s.CheckedAt = time.Time{}
	return saveOrigin(root, *s)
}

// Put back the exact entry that was moved, even when it raced with a path
// replacement and is a symlink or directory. Never replace a newer entry.
func undoMove(root string, src, q *os.File, s *originState) error {
	err := unix.Renameat2(int(q.Fd()), qname(s.Blob), int(src.Fd()), path.Base(s.Path), unix.RENAME_NOREPLACE)
	if err != nil {
		return fmt.Errorf("original path %q could not be restored; the preserved entry is at %s: %w", s.Path, path.Join(root, quarantine, qname(s.Blob)), err)
	}
	if err = syncMove(src, q); err != nil {
		return err
	}
	// A rename updates inode change time. Refresh it only for the same inode
	// with the same size and modification time, never for a replacement.
	f, err := openRegular(src, path.Base(s.Path))
	if err == nil {
		id, e := identify(f)
		f.Close()
		if e != nil {
			return e
		}
		expected := s.Original
		expected.Ctime = id.Ctime
		if id == expected {
			s.Original = id
		}
	}
	s.Moving = time.Time{}
	s.Verified = false
	s.Quiescent = fileID{}
	s.CheckedAt = time.Time{}
	return saveOrigin(root, *s)
}

func Expire(ctx context.Context, root string, b Blob, now time.Time) error {
	return expireWithLease(ctx, root, b, now, func(f *os.File) error { _, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_RDLCK); return err })
}

func expireWithLease(ctx context.Context, root string, b Blob, now time.Time, readLease func(*os.File) error) error {
	if !b.valid() || now.IsZero() {
		return errors.New("invalid expiry request")
	}
	originMu.Lock()
	defer originMu.Unlock()
	s, err := readOrigin(root, b)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if s.StageRemoved && !s.Released {
		return nil
	}
	eligible, err := currentOriginal(root, s)
	if err != nil || !eligible {
		return err
	}
	src, err := openDir(root, path.Dir(b.Path), false)
	if err != nil {
		return err
	}
	defer src.Close()
	q, err := openDir(root, quarantine, true)
	if err != nil {
		return err
	}
	defer q.Close()
	name := qname(b)
	srcFD, qFD := int(src.Fd()), int(q.Fd())
	if s.Moving.IsZero() {
		var existing unix.Stat_t
		if e := unix.Fstatat(qFD, name, &existing, unix.AT_SYMLINK_NOFOLLOW); e == nil {
			return fmt.Errorf("expiry recovery entry already exists at %s", path.Join(quarantine, name))
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
		s.Moving = now.UTC()
		if err = saveOrigin(root, s); err != nil {
			return err
		}
	}
	var pending unix.Stat_t
	err = unix.Fstatat(qFD, name, &pending, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, os.ErrNotExist) {
		if s.Verified {
			return finishExpired(root, &s)
		} // Unlink completed before the crash.
		candidate := s
		candidate.Moving = time.Time{}
		match, e := currentOriginal(root, candidate)
		if e != nil {
			return e
		}
		if !match {
			s.Moving = time.Time{}
			return saveOrigin(root, s)
		}
		if err = unix.Renameat2(srcFD, path.Base(b.Path), qFD, name, unix.RENAME_NOREPLACE); err != nil {
			return err
		}
		if err = syncMove(src, q); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	// Post-rename validation closes the window between checking and moving
	// the source. Keep a raced-in replacement even when it contains identical bytes.
	f, err := openRegular(q, name)
	if err != nil {
		return undoMove(root, src, q, &s)
	}
	defer f.Close()
	id, err := identify(f)
	if err != nil {
		return err
	}
	expected := s.Original
	expected.Ctime = id.Ctime // rename changes ctime
	if id != expected {
		return undoMove(root, src, q, &s)
	}
	yes, err := wasReceived(root, b)
	if err != nil {
		return err
	}
	if yes {
		return undoMove(root, src, q, &s)
	}
	// Prefer a kernel lease to exclude an existing writable handle. On storage
	// without leases, require two independent checks of the quarantined inode,
	// separated by a maintenance interval, before reclaiming its bytes.
	leaseErr := readLease(f)
	leased := leaseErr == nil
	if leased {
		defer unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
	} else if errors.Is(leaseErr, unix.EAGAIN) {
		return undoMove(root, src, q, &s)
	} else if !errors.Is(leaseErr, unix.ENOSYS) && !errors.Is(leaseErr, unix.EOPNOTSUPP) && !errors.Is(leaseErr, unix.EINVAL) && !errors.Is(leaseErr, unix.EPERM) && !errors.Is(leaseErr, unix.EACCES) && !errors.Is(leaseErr, unix.ENOTTY) {
		return errors.Join(leaseErr, undoMove(root, src, q, &s))
	}
	if !s.CheckedAt.IsZero() && id != s.Quiescent {
		return undoMove(root, src, q, &s)
	}
	cid, err := content.Hash(ctx, f)
	if err != nil {
		return errors.Join(err, undoMove(root, src, q, &s))
	}
	after, err := identify(f)
	if err != nil {
		return err
	}
	if cid != b.CID || id != after {
		return undoMove(root, src, q, &s)
	}
	if !leased {
		if s.CheckedAt.IsZero() {
			s.Quiescent = id
			s.CheckedAt = now.UTC()
			return saveOrigin(root, s)
		}
		if now.Sub(s.CheckedAt) < time.Second {
			return nil
		}
	}
	s.Verified = true
	if err = saveOrigin(root, s); err != nil {
		return err
	}
	if leased {
		lease, err := unix.FcntlInt(f.Fd(), unix.F_GETLEASE, 0)
		if err != nil || lease != unix.F_RDLCK {
			return errors.Join(err, undoMove(root, src, q, &s))
		}
	}
	after, err = identify(f)
	if err != nil {
		return err
	}
	if id != after {
		return undoMove(root, src, q, &s)
	}
	match, err := nameIs(q, name, id)
	if err != nil || !match {
		return fmt.Errorf("expiry recovery entry changed: %q", path.Join(quarantine, name))
	}
	if err = unix.Unlinkat(qFD, name, 0); err != nil {
		return err
	}
	if err = q.Sync(); err != nil {
		return err
	}
	return finishExpired(root, &s)
}

// A manual pull takes ownership of the visible file. Undo an unfinished
// quarantine before checking the destination, including after process death.
func restoreForPull(root string, d *os.File, b Blob) error {
	return restorePending(root, d, b, true)
}

func restorePending(root string, d *os.File, b Blob, newGeneration bool) error {
	s, err := readOrigin(root, b)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || s.Moving.IsZero() {
		return err
	}
	q, err := openDir(root, quarantine, false)
	if err != nil {
		return err
	}
	defer q.Close()
	var st unix.Stat_t
	err = unix.Fstatat(int(q.Fd()), qname(b), &st, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil {
		// The prior TTL already removed the visible path. Finalization starts
		// a fresh lifetime if this explicit pull chooses temporary custody.
		if newGeneration {
			s.ExpiredAt = s.Moving
		}
		return undoMove(root, d, q, &s)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if s.Verified {
		return finishExpired(root, &s)
	}
	s.Moving = time.Time{}
	return saveOrigin(root, s)
}

// RestorePending cancels an in-progress expiry whose deadline changed. It
// preserves the staging timestamp so an extension still uses the original
// clock. A verified unlink that finished before a crash is simply recorded.
func RestorePending(ctx context.Context, root string, b Blob) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	originMu.Lock()
	defer originMu.Unlock()
	s, err := readOrigin(root, b)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || s.Moving.IsZero() {
		return err
	}
	d, err := openDir(root, path.Dir(b.Path), true)
	if err != nil {
		return err
	}
	defer d.Close()
	return restorePending(root, d, b, false)
}
