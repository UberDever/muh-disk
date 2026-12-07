package catalog

import (
	"context"
	"crypto/rand"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ScanCache remembers directory entries between a review and subsequent scans
// in the same repository session. Git routing and ignore decisions stay live.
type ScanCache struct {
	mu       sync.Mutex
	root     string
	probeDev uint64
	reliable bool
	dirs     map[string]directoryListing
}

type directoryListing struct {
	id      fileID
	entries []os.DirEntry
}

type scanCacheKey struct{}

func WithScanCache(ctx context.Context, cache *ScanCache) context.Context {
	return context.WithValue(ctx, scanCacheKey{}, cache)
}

func listWorktreeDir(dir *os.File, old directoryListing, clock fileID) (directoryListing, error) {
	var before fileID
	cache := clock.Dev != 0
	if cache {
		var err error
		before, err = identify(dir)
		if err != nil {
			return directoryListing{}, err
		}
		// With coarse or racing timestamps two different listings might have
		// the same fingerprint. Only retain times older than the filesystem clock sample.
		cache = before.Ino != 0 && before.Dev == clock.Dev && before.Mtime > 0 && before.Ctime > 0 && before.Mtime < clock.Ctime && before.Ctime < clock.Ctime
		if cache && before == old.id {
			return old, nil
		}
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return directoryListing{}, err
	}
	listing := directoryListing{entries: entries}
	if cache {
		after, err := identify(dir)
		if err != nil {
			return directoryListing{}, err
		}
		if after == before {
			listing.id = after
		}
	}
	return listing, nil
}

func walkWorktree(ctx context.Context, root string, clock fileID, visit func(string, os.FileMode) error) error {
	cache, _ := ctx.Value(scanCacheKey{}).(*ScanCache)
	var previous, next map[string]directoryListing
	if cache != nil {
		cache.mu.Lock()
		if cache.probeDev != clock.Dev || cache.root != root {
			cache.reliable = clock.Dev != 0 && probeDirectoryTimes(root, clock.Dev)
			cache.probeDev = clock.Dev
			cache.root, cache.dirs = root, nil
		}
		if cache.reliable {
			previous = cache.dirs
			next = make(map[string]directoryListing, len(previous))
		}
		cache.mu.Unlock()
	}
	if next == nil {
		clock = fileID{}
	}
	dirs := []string{"."}
	for len(dirs) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		// openDir traverses each component with O_NOFOLLOW. Replacing a
		// subdirectory by a symlink can never send the walk outside the repo.
		d, err := openDir(root, rel, false)
		if err != nil {
			return err
		}
		listing, err := listWorktreeDir(d, previous[rel], clock)
		d.Close()
		if err != nil {
			return err
		}
		if listing.id.Ino != 0 {
			next[rel] = listing
		}
		for _, entry := range listing.entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			p := filepath.Join(rel, entry.Name())
			if !safePath(p) {
				continue
			}
			if entry.IsDir() {
				dirs = append(dirs, p)
				continue
			}
			if err = visit(p, entry.Type()); err != nil {
				return err
			}
		}
	}
	if next != nil {
		cache.mu.Lock()
		if cache.root == root && cache.probeDev == clock.Dev && cache.reliable {
			cache.dirs = next
		}
		cache.mu.Unlock()
	}
	return nil
}

// A file timestamp probe cannot establish how a provider treats directory
// timestamps. Verify changes to a disposable directory once per repo session.
func probeDirectoryTimes(root string, dev uint64) bool {
	parent, err := openDir(root, cacheDir, false)
	if err != nil {
		return false
	}
	defer parent.Close()
	name := tempPrefix + rand.Text()
	if err = unix.Mkdirat(int(parent.Fd()), name, 0700); err != nil {
		return false
	}
	defer unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	dir := os.NewFile(uintptr(fd), name)
	defer dir.Close()
	// Replacing an entry can preserve size and mtime. A trustworthy ctime
	// must distinguish those versions despite the restored mtime.
	stamp := func() (fileID, error) {
		if err := unix.Mkdirat(fd, "child", 0700); err != nil {
			return fileID{}, err
		}
		if err := unix.Unlinkat(fd, "child", unix.AT_REMOVEDIR); err != nil {
			return fileID{}, err
		}
		times := []unix.Timeval{{Sec: 1000000000}, {Sec: 1000000000}}
		if err := unix.Futimes(fd, times); err != nil {
			return fileID{}, err
		}
		return identify(dir)
	}
	a, err := stamp()
	if err != nil {
		return false
	}
	b, err := stamp()
	if err == nil && a.Ctime == b.Ctime {
		time.Sleep(4 * time.Millisecond)
		b, err = stamp()
	}
	return err == nil && b.Dev == dev && b.Ino != 0 && a.Ino == b.Ino && a.Mtime == b.Mtime && b.Ctime > a.Ctime && b.Ctime > b.Mtime
}
