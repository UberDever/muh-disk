package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"golang.org/x/sys/unix"
)

const cacheDir = ".git/muh-disk-native/catalog"
const hashCacheFile = "blob-hashes-v1.json"
const maxHashCacheBytes = 64 << 20

type cachedHash struct {
	ID      fileID
	CID     string
	Applied bool `json:",omitempty"`
}

type hashCache struct {
	hashes  atomic.Int64
	clock   fileID
	mu      sync.Mutex
	entries map[string]cachedHash
	dirty   bool
}

const clockFile = "clock-probe-v1"
const probeTime = 1000000000
const probeMark = "muh-disk clock v1"

// Reuse the probe inode so a filesystem with a one-second clock can demonstrate
// an advancing ctime across scans. Synthetic ctime that just mirrors mtime can
// never pass: both samples must have the exact same deliberately restored mtime.
func probeClock(dir *os.File) fileID {
	flags := unix.O_RDWR | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Openat(int(dir.Fd()), clockFile, flags|unix.O_CREAT|unix.O_EXCL, 0600)
	created := err == nil
	if errors.Is(err, unix.EEXIST) {
		fd, err = unix.Openat(int(dir.Fd()), clockFile, flags, 0)
	}
	if err != nil {
		return fileID{}
	}
	f := os.NewFile(uintptr(fd), clockFile)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		return fileID{}
	}
	var marker [len(probeMark) + 1]byte
	copy(marker[:], probeMark)
	if !created {
		if st.Size != int64(len(marker)) {
			return fileID{}
		}
		if _, err := f.ReadAt(marker[:], 0); err != nil || string(marker[:len(probeMark)]) != probeMark || marker[len(probeMark)] > 1 {
			return fileID{}
		}
	}
	stamp := func() (fileID, error) {
		marker[len(probeMark)] ^= 1
		if _, err := f.WriteAt(marker[:], 0); err != nil {
			return fileID{}, err
		}
		if err := unix.Futimes(fd, []unix.Timeval{{Sec: probeTime}, {Sec: probeTime}}); err != nil {
			return fileID{}, err
		}
		return identify(f)
	}
	sentinel := int64(probeTime) * int64(time.Second)
	a, err := identify(f)
	if created || (err == nil && a.Mtime != sentinel) {
		// A previous process may have exited between writing and restoring mtime.
		a, err = stamp()
	}
	if err != nil || a.Mtime != sentinel {
		return fileID{}
	}
	b, err := stamp()
	if err == nil && a.Ctime == b.Ctime && b.Ctime > sentinel {
		time.Sleep(4 * time.Millisecond)
		b, err = stamp()
	}
	if err != nil || !clockAdvanced(a, b, sentinel) {
		return fileID{}
	}
	return b
}

func clockAdvanced(a, b fileID, sentinel int64) bool {
	return b.Ino != 0 && b.Dev != 0 && a.Ino == b.Ino && a.Dev == b.Dev && a.Size == b.Size &&
		a.Mtime == sentinel && b.Mtime == sentinel && a.Ctime > sentinel && b.Ctime > a.Ctime
}

func loadHashCache(root string) *hashCache {
	c := &hashCache{entries: make(map[string]cachedHash)}
	d, err := openDir(root, cacheDir, true)
	if err != nil {
		return c
	}
	defer d.Close()
	c.clock = probeClock(d)
	if c.clock.Ino == 0 {
		return c
	}
	f, err := openRegular(d, hashCacheFile)
	if err != nil {
		return c
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() > maxHashCacheBytes {
		return c
	}
	var entries map[string]cachedHash
	dec := json.NewDecoder(io.LimitReader(f, maxHashCacheBytes))
	if dec.Decode(&entries) == nil && entries != nil && dec.Decode(new(any)) == io.EOF {
		c.entries = entries
	}
	return c
}

func (c *hashCache) trustworthy(id fileID) bool {
	return c.clock.Ino != 0 && id.Dev == c.clock.Dev && id.Ino != 0 && id.Ctime > 0 && id.Ctime < c.clock.Ctime
}

// A cache entry is created only for bytes read after the filesystem clock
// already advanced past their ctime. This excludes same-tick ("racy") writes.
func (c *hashCache) get(p string, id fileID) (cachedHash, bool) {
	if !c.trustworthy(id) {
		return cachedHash{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.entries[p]
	return v, ok && v.ID == id && content.ValidCID(v.CID)
}

func (c *hashCache) hash(ctx context.Context, p string, f *os.File, id fileID) (string, error) {
	if v, ok := c.get(p, id); ok {
		return v.CID, nil
	}
	c.hashes.Add(1)
	cid, err := content.Hash(ctx, f)
	if err != nil {
		return "", err
	}
	after, err := identify(f)
	if err != nil {
		return "", err
	}
	if after != id {
		return "", fmt.Errorf("file %q changed during scan; retry", p)
	}
	if c.trustworthy(id) {
		c.mu.Lock()
		c.entries[p] = cachedHash{ID: id, CID: cid}
		c.dirty = true
		c.mu.Unlock()
	}
	return cid, nil
}

// Save only after all scan workers finish. Concurrent sessions may replace
// each other's hints; future lookups always verify the full identity.
func (c *hashCache) save(root string, local map[string]bool) {
	for p := range c.entries {
		if !local[p] {
			delete(c.entries, p)
			c.dirty = true
		}
	}
	if !c.dirty {
		return
	}
	d, err := openDir(root, cacheDir, true)
	if err != nil {
		return
	}
	defer d.Close()
	f, err := tempFile(d)
	if err != nil {
		return
	}
	defer unix.Unlinkat(int(d.Fd()), f.Name(), 0)
	err = json.NewEncoder(f).Encode(c.entries)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		_ = unix.Renameat(int(d.Fd()), f.Name(), int(d.Fd()), hashCacheFile)
	}
}

func statRegularAt(d *os.File, name string) (fileID, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(int(d.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fileID{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fileID{}, fmt.Errorf("%q is not a regular file", name)
	}
	return fileID{uint64(st.Dev), uint64(st.Ino), st.Mtim.Nano(), st.Ctim.Nano(), st.Size}, nil
}

// A verified foreign copy can first acquire a local baseline during a commit.
// Repair it if the user has since cleared that part of the local state.
func baselineMatches(root string, b Blob) (bool, error) {
	raw, err := readRecord(root, path.Join(baselines, key(b.Path)))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return string(raw) == b.CID, err
}
