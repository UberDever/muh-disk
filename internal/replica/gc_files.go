package replica

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

func changedFileType(err error) bool {
	return errors.Is(err, errFileType) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP)
}

// Use a confined Root for operations and verify it is the real directory at
// this path. openWorkDir refuses symlink components, including links inside
// the repository that would otherwise be legal to follow through os.Root.
func gcDirectory(root *os.Root, p string) (*os.Root, error) {
	current, err := openWorkDir(root, p)
	if err != nil {
		return nil, err
	}
	defer current.Close()
	dir, err := root.OpenRoot(p)
	if err != nil {
		return nil, err
	}
	if err = sameDirectory(current, dir); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func checkDirectory(root *os.Root, p string, dir *os.Root) error {
	current, err := openWorkDir(root, p)
	if err != nil {
		return err
	}
	defer current.Close()
	return sameDirectory(current, dir)
}

func sameDirectory(current *os.File, dir *os.Root) error {
	want, err := current.Stat()
	if err != nil {
		return err
	}
	got, err := dir.Stat(".")
	if err == nil && !os.SameFile(want, got) {
		err = errFileType
	}
	return err
}

// Return the removed file's info. A different file, type, or content is an
// owner's working change. Keep it even if a replacement happens during hashing.
func removeVerified(root *os.Root, p, want string) (os.FileInfo, error) {
	parent := path.Dir(p)
	dir, err := gcDirectory(root, parent)
	if changedFileType(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name := path.Base(p)
	before, err := dir.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, err
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !sameRegularFile(before, opened) {
		return nil, err
	}
	hash, _, err := fileDigest(f)
	if err != nil || hash != want {
		return nil, err
	}
	if err := checkDirectory(root, parent, dir); err != nil {
		if changedFileType(err) {
			return nil, nil
		}
		return nil, err
	}
	now, err := dir.Lstat(name)
	if err != nil || !sameRegularFile(before, now) {
		return nil, err
	}
	if err := dir.Remove(name); err != nil {
		return nil, err
	}
	return now, nil
}

// The temp reservation is independent of every Git/transfer lock. GC can
// clean up a crashed download while another download is waiting on the network.
func collectSiblingTemps(root *os.Root, counts *gcCounts) error {
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) || p == "." && err == nil {
			return nil
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDir(d.Name()) || !workFolderPath(p) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !transferTempName(d.Name()) || d.Name() != strings.ToLower(d.Name()) {
			return nil
		}
		dir, err := gcDirectory(root, path.Dir(p))
		if os.IsNotExist(err) || changedFileType(err) {
			return nil
		}
		if err != nil {
			return err
		}
		defer dir.Close()
		siblingTemps.Lock()
		defer siblingTemps.Unlock()
		before, err := d.Info()
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		now, err := dir.Lstat(d.Name())
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || !sameRegularFile(before, now) {
			return err
		}
		for active := range siblingTemps.active {
			// A rename can move the directory or the inode. An owner's
			// replacement at an active path must stay there as well.
			if os.SameFile(active.info, now) {
				return nil
			}
			if active.name == d.Name() {
				parent, err := dir.Stat(".")
				if err != nil {
					return err
				}
				owner, err := active.dir.Stat(".")
				if err != nil {
					return err
				}
				if os.SameFile(parent, owner) {
					return nil
				}
			}
		}
		if err = dir.Remove(d.Name()); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		counts.temps++
		counts.bytes += now.Size()
		pruneEmptyParents(root, path.Dir(p))
		return nil
	})
}
