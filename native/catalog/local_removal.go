package catalog

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/UberDever/muh-disk/native/gitstore"
	"io"
	"os"
	"path"
	"slices"

	"golang.org/x/sys/unix"
)

// LocalRemoval binds a review row to one file and its immediate directory.
// SHA256 is added when the user selects this row for confirmation.
type LocalRemoval struct {
	Path, Kind           string
	File                 fileID
	ParentDev, ParentIno uint64
	SHA256               string `json:",omitempty"`
}

var errRemovalChanged = errors.New("file or containing folder changed; refresh the review before deleting")

func RemovalCandidate(root, p, kind string) (LocalRemoval, error) {
	if !safePath(p) || (kind != "added" && kind != "restored" && kind != "modified") {
		return LocalRemoval{}, fmt.Errorf("cannot remove %q from this review", p)
	}
	dir, err := openDir(root, path.Dir(p), false)
	if err != nil {
		return LocalRemoval{}, err
	}
	defer dir.Close()
	var parent, st unix.Stat_t
	if err = unix.Fstat(int(dir.Fd()), &parent); err != nil {
		return LocalRemoval{}, err
	}
	if err = unix.Fstatat(int(dir.Fd()), path.Base(p), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return LocalRemoval{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Ino == 0 || parent.Ino == 0 {
		return LocalRemoval{}, errRemovalChanged
	}
	id := fileID{uint64(st.Dev), uint64(st.Ino), st.Mtim.Nano(), st.Ctim.Nano(), st.Size}
	return LocalRemoval{Path: p, Kind: kind, File: id, ParentDev: uint64(parent.Dev), ParentIno: uint64(parent.Ino)}, nil
}

// RemovalKind repeats review eligibility for one existing path without walking
// the worktree or hashing unrelated payloads. Treat the full Git index and
// committed catalog as authoritative if another process integrated metadata.
func RemovalKind(ctx context.Context, root, p string, rules Rules) (string, error) {
	if !safePath(p) {
		return "", fmt.Errorf("unsafe review path %q", p)
	}
	keyName := key(p)
	raw, err := readRecord(root, path.Join(tombstones, keyName))
	if err == nil {
		if _, err = logicalRecord(tombstones, keyName, raw); err != nil {
			return "", err
		}
		return "restored", nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	raw, err = readRecord(root, path.Join(pointers, keyName))
	if err == nil {
		fields, err := decode(raw, 'b', 3)
		if err != nil {
			return "", err
		}
		working, err := fieldsBlob(fields)
		if err != nil {
			return "", err
		}
		if working.Path != p {
			return "", errors.New("blob pointer path changed")
		}
		all, err := List(root)
		if err != nil {
			return "", err
		}
		var committed Blob
		for _, b := range all {
			if b.Path == p {
				committed = b
				break
			}
		}
		return reviewBlob(ctx, root, working, committed, rules, &hashCache{})
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	tracked, err := gitstore.Tracked(root)
	if err != nil {
		return "", err
	}
	if !slices.Contains(tracked, p) {
		ignored, err := gitstore.Ignored(root, p)
		if ignored || err != nil {
			return "", err
		}
		return "added", nil
	}
	changed, err := gitstore.ReviewTracked(root, 0, 0, map[string]bool{p: true})
	if err != nil {
		return "", err
	}
	return trackedChange(root, p, changed[p], rules)
}

func (r LocalRemoval) check(root string) error {
	current, err := RemovalCandidate(root, r.Path, r.Kind)
	if err != nil {
		return err
	}
	current.SHA256 = r.SHA256
	if current != r {
		return errRemovalChanged
	}
	return nil
}

func removalDigest(ctx context.Context, f *os.File) (string, error) {
	sum := sha256.New()
	buf := make([]byte, 128<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := f.Read(buf)
		sum.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), nil
}

// PrepareLocalRemoval hashes only the selected row while the user confirms.
func PrepareLocalRemoval(ctx context.Context, root string, r LocalRemoval) (LocalRemoval, error) {
	if err := r.check(root); err != nil {
		return LocalRemoval{}, err
	}
	dir, err := openDir(root, path.Dir(r.Path), false)
	if err != nil {
		return LocalRemoval{}, err
	}
	defer dir.Close()
	f, err := openRegular(dir, path.Base(r.Path))
	if err != nil {
		return LocalRemoval{}, err
	}
	defer f.Close()
	before, err := identify(f)
	if err != nil {
		return LocalRemoval{}, err
	}
	if before != r.File {
		return LocalRemoval{}, errRemovalChanged
	}
	if r.SHA256, err = removalDigest(ctx, f); err != nil {
		return LocalRemoval{}, err
	}
	if err = r.check(root); err != nil {
		return LocalRemoval{}, err
	}
	return r, nil
}

// The no-replace move isolates the entry from its public name before unlink.
// A crash or failed rollback leaves the original bytes at a predictable path.
const removalQuarantine = ".git/muh-disk-native/catalog/local-removal"

// Moving the reviewed file can change ctime. If its attributes refresh during
// the read, require one more complete, stable read of the confirmed bytes.
func verifyMovedRemoval(ctx context.Context, f *os.File, r LocalRemoval) (fileID, error) {
	before, err := identify(f)
	if err != nil {
		return fileID{}, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		expected := r.File
		expected.Ctime = before.Ctime
		if before != expected {
			break
		}
		digest, err := removalDigest(ctx, f)
		if err != nil {
			return fileID{}, err
		}
		if digest != r.SHA256 {
			break
		}
		after, err := identify(f)
		if err != nil {
			return fileID{}, err
		}
		if after == before {
			return after, nil
		}
		before = after
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return fileID{}, err
		}
	}
	return fileID{}, errRemovalChanged
}

func RemoveReviewedLocal(ctx context.Context, root string, r LocalRemoval) error {
	if len(r.SHA256) != sha256.Size*2 {
		return errors.New("select the file for deletion first")
	}
	if err := r.check(root); err != nil {
		return err
	}
	dir := path.Dir(r.Path)
	base := path.Base(r.Path)
	src, err := openDir(root, dir, false)
	if err != nil {
		return err
	}
	defer src.Close()
	var sourceParent unix.Stat_t
	if err = unix.Fstat(int(src.Fd()), &sourceParent); err != nil {
		return err
	}
	if uint64(sourceParent.Dev) != r.ParentDev || uint64(sourceParent.Ino) != r.ParentIno {
		return errRemovalChanged
	}
	q, err := openDir(root, path.Join(removalQuarantine, dir), true)
	if err != nil {
		return err
	}
	defer q.Close()
	srcfd, qfd := int(src.Fd()), int(q.Fd())
	if err = r.check(root); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = unix.Renameat2(srcfd, base, qfd, base, unix.RENAME_NOREPLACE); err != nil {
		return fmt.Errorf("move %q to %q before removal: %w", r.Path, path.Join(root, removalQuarantine, r.Path), err)
	}
	restore := func(cause error) error {
		if err := unix.Renameat2(qfd, base, srcfd, base, unix.RENAME_NOREPLACE); err != nil {
			return fmt.Errorf("%w; preserved file at %q: %v", cause, path.Join(root, removalQuarantine, r.Path), err)
		}
		return errors.Join(cause, syncMove(src, q))
	}
	if err = syncMove(src, q); err != nil {
		return restore(err)
	}
	f, err := openRegular(q, base)
	if err != nil {
		return restore(err)
	}
	defer f.Close()
	// A read lease catches writers that opened the file before the move.
	// Shared Android storage can decline leases, so byte and identity checks
	// are still required on every filesystem.
	_, leaseErr := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_RDLCK)
	if leaseErr == nil {
		defer unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
	} else if !errors.Is(leaseErr, unix.EPERM) && !errors.Is(leaseErr, unix.EACCES) && !errors.Is(leaseErr, unix.ENOSYS) && !errors.Is(leaseErr, unix.ENOTTY) && !errors.Is(leaseErr, unix.EINVAL) && !errors.Is(leaseErr, unix.EOPNOTSUPP) {
		return restore(leaseErr)
	}
	verified, err := verifyMovedRemoval(ctx, f, r)
	if err != nil {
		return restore(err)
	}
	current, err := openDir(root, dir, false)
	if err != nil {
		return restore(err)
	}
	defer current.Close()
	var st unix.Stat_t
	if err = unix.Fstat(int(current.Fd()), &st); err != nil {
		return restore(err)
	}
	if uint64(st.Dev) != r.ParentDev || uint64(st.Ino) != r.ParentIno {
		return restore(errRemovalChanged)
	}
	if leaseErr == nil {
		lease, err := unix.FcntlInt(f.Fd(), unix.F_GETLEASE, 0)
		if err != nil {
			return restore(err)
		}
		if lease != unix.F_RDLCK {
			return restore(errRemovalChanged)
		}
	}
	// Reopen without following symlinks so the final check refers to the
	// current directory entry, even on storage with cached lookup attributes.
	named, err := openRegular(q, base)
	if err != nil {
		return restore(err)
	}
	defer named.Close()
	final, err := identify(named)
	if err != nil {
		return restore(err)
	}
	if final != verified {
		return restore(errRemovalChanged)
	}
	if err = ctx.Err(); err != nil {
		return restore(err)
	}
	if err = unix.Unlinkat(qfd, base, 0); err != nil {
		return restore(err)
	}
	return q.Sync()
}
