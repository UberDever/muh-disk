package replica

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// FoldersOverlap reports whether either folder contains the other.
func FoldersOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ab, err := filepath.Rel(a, b)
	ba, err2 := filepath.Rel(b, a)
	return err == nil && filepath.IsLocal(ab) || err2 == nil && filepath.IsLocal(ba)
}

func plainDirectory(lstat func(string) (os.FileInfo, error)) error {
	for _, marker := range []string{".muh-disk", ".git"} {
		st, err := lstat(marker)
		if err == nil && marker == ".git" && st.IsDir() {
			_, err = lstat(".git/HEAD")
		}
		if err == nil {
			return errors.New("choose a plain archive folder outside repositories")
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// Pin each real directory before descending. os.Root confines directory
// creation and file publication even if another app changes a parent path.
func archiveSubdir(root *os.Root, rel string, create bool) (*os.Root, error) {
	dir, err := root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if err = plainDirectory(dir.Lstat); err != nil {
			break
		}
		if part == "." {
			continue
		}
		if part == "" || part == ".." || strings.EqualFold(part, ".git") || strings.EqualFold(part, ".muh-disk") {
			err = errors.New("invalid archive folder")
			break
		}
		var before os.FileInfo
		before, err = dir.Lstat(part)
		if create && os.IsNotExist(err) {
			if err = dir.Mkdir(part, 0755); err != nil && !os.IsExist(err) {
				break
			}
			if err = syncDirectory(dir); err != nil {
				break
			}
			before, err = dir.Lstat(part)
		}
		if err != nil {
			break
		}
		if !before.IsDir() {
			err = fmt.Errorf("archive folder %s: %w", part, errFileType)
			break
		}
		var child *os.Root
		child, err = dir.OpenRoot(part)
		if err != nil {
			break
		}
		dir.Close()
		dir = child
		opened, statErr := dir.Stat(".")
		if statErr != nil || !os.SameFile(opened, before) {
			err = errors.New("archive directory changed")
			break
		}
	}
	if err == nil {
		err = plainDirectory(dir.Lstat)
	}
	if err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func (r *Repo) archiveDirectory(folder string, create bool) (*os.Root, error) {
	if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder {
		return nil, errors.New("choose an absolute archive folder")
	}
	for _, owned := range []string{r.Folder, r.Root} {
		if FoldersOverlap(owned, folder) {
			return nil, errors.New("choose an archive folder outside the repository")
		}
	}
	ancestor := folder
	var ancestorInfo os.FileInfo
	for {
		var err error
		ancestorInfo, err = os.Lstat(ancestor)
		if err == nil {
			break
		}
		if !create || !os.IsNotExist(err) {
			return nil, err
		}
		ancestor = filepath.Dir(ancestor)
	}
	physical, err := filepath.EvalSymlinks(ancestor)
	if err != nil || physical != ancestor {
		return nil, errors.New("choose a real archive folder without symbolic links")
	}
	for dir := ancestor; ; dir = filepath.Dir(dir) {
		base := filepath.Base(dir)
		if strings.EqualFold(base, ".git") || strings.EqualFold(base, ".muh-disk") {
			return nil, errors.New("choose an archive folder outside repository metadata")
		}
		err := plainDirectory(func(name string) (os.FileInfo, error) {
			return os.Lstat(filepath.Join(dir, name))
		})
		if err != nil && !os.IsPermission(err) {
			return nil, err
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	root, err := os.OpenRoot(ancestor)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(opened, ancestorInfo) {
		return nil, errors.New("archive directory changed while opening")
	}
	rel, err := filepath.Rel(ancestor, folder)
	if err != nil {
		return nil, err
	}
	return archiveSubdir(root, rel, create)
}

type archiveCopy struct {
	node                Node
	source, destination os.FileInfo
}

func stillArchiveFile(root *os.Root, p string, before os.FileInfo) bool {
	f, err := openRegular(root, p)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	return err == nil && sameRegularFile(before, st)
}

type archiveReader struct {
	context.Context
	io.Reader
}

func (r archiveReader) Read(p []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

var errArchiveContent = errors.New("bytes do not match the committed blob")

// Hash bytes read from the named file, including after publishing an archive
// copy. File identity before and after the read ties the hash to that pathname.
func verifyArchiveFile(ctx context.Context, root *os.Root, p string, n Node, dst io.Writer, durable bool) (os.FileInfo, error) {
	f, err := openRegular(root, p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if before.Size() != n.Size {
		return nil, errArchiveContent
	}
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(dst, h), archiveReader{ctx, io.LimitReader(f, n.Size)})
	if err != nil {
		return nil, err
	}
	if size != n.Size || hex.EncodeToString(h.Sum(nil)) != n.SHA256 || !stillArchiveFile(root, p, before) {
		return nil, errArchiveContent
	}
	if durable {
		if err := f.Sync(); err != nil {
			return nil, err
		}
	}
	return before, nil
}

func (r *Repo) verifyArchiveSource(ctx context.Context, root *os.Root, p string, n Node, dst io.Writer) (os.FileInfo, error) {
	st, err := verifyArchiveFile(ctx, root, p, n, dst, false)
	if os.IsNotExist(err) || errors.Is(err, errFileType) || errors.Is(err, errArchiveContent) {
		// A replacement or a gap at this path cannot lend its old clock to
		// bytes that might be downloaded again.
		err = errors.Join(err, r.index.forgetResidence(p, n.SHA256))
	}
	return st, err
}

func (r *Repo) copyToArchive(ctx context.Context, source, archive *os.Root, p string, n Node) (out archiveCopy, err error) {
	dir, err := archiveSubdir(archive, filepath.Dir(p), true)
	if err != nil {
		return out, err
	}
	defer dir.Close()
	name := filepath.Base(p)
	_, err = dir.Lstat(name)
	if os.IsNotExist(err) {
		tmp, err := createSibling(dir, name)
		if err != nil {
			return out, err
		}
		defer tmp.close()
		out.source, err = r.verifyArchiveSource(ctx, source, p, n, tmp.f)
		if err != nil {
			return out, fmt.Errorf("source: %w", err)
		}
		if err = tmp.f.Sync(); err != nil {
			return out, err
		}
		// No-replace publication also handles another writer winning the race.
		// The named destination below must verify in either case.
		if err = tmp.install(dir, name, ""); err != nil && !os.IsExist(err) {
			return out, err
		}
	} else {
		if err != nil {
			return out, err
		}
		out.source, err = r.verifyArchiveSource(ctx, source, p, n, io.Discard)
		if err != nil {
			return out, fmt.Errorf("source: %w", err)
		}
	}
	out.destination, err = verifyArchiveFile(ctx, dir, name, n, io.Discard, true)
	if err != nil {
		return out, fmt.Errorf("archive copy: %w", err)
	}
	if os.SameFile(out.source, out.destination) {
		return out, errors.New("archive and source are the same file")
	}
	if err := syncDirectory(dir); err != nil {
		return out, err
	}
	out.node = n
	return out, nil
}
