package content

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/UberDever/muh-disk/native/internal/atomicfile"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/ipfs/go-cid"
	format "github.com/ipfs/go-ipld-format"
	car "github.com/ipld/go-car/v2"
	"github.com/ipld/go-car/v2/blockstore"
	"github.com/ipld/go-car/v2/index"
	"golang.org/x/sys/unix"
)

// Each retained outbound file owns a complete indexed UnixFS CAR. Unlinking
// one archive releases its private copy without collecting shared incoming
// blocks, metadata packs or other staged versions.
type indexedArchive struct {
	info  os.FileInfo
	index index.Index
}
type archiveCache = lru.Cache[string, indexedArchive]

func newArchiveCache() *archiveCache {
	cache, _ := lru.New[string, indexedArchive](8)
	return cache
}

func (n *Node) stagePath(key string) string { return filepath.Join(n.staging, key+".car") }

func (n *Node) HasStage(key string) (bool, error) {
	if !ValidCID(key) {
		return false, errors.New("invalid staged CID")
	}
	st, err := os.Lstat(n.stagePath(key))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, errors.New("invalid staging archive")
	}
	return true, nil
}

// The kernel releases this lock when a writer is killed. On next open we can
// discard its unfinished archive while other processes keep staging normally.
// Android shared storage does not consistently support flock or hard links.
func lockBuild(path string) (*net.UnixConn, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(abs))
	return net.ListenUnixgram("unixgram", &net.UnixAddr{Name: "@muh-disk-stage-" + hex.EncodeToString(sum[:]), Net: "unixgram"})
}

func clearAbandonedStages(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".building-") || e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		lock, err := lockBuild(path)
		if errors.Is(err, unix.EADDRINUSE) {
			continue
		}
		if err != nil {
			return err
		}
		err = os.Remove(path)
		lock.Close()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Start with a correctly sized CAR header; all CIDs in this import profile
// have the same encoded length. The UnixFS root becomes known at EOF.
func (n *Node) Stage(ctx context.Context, r io.Reader) (string, error) {
	return n.stage(ctx, r, "")
}

// StageExpected publishes the archive only if the input still matches the
// reviewed CID. Concurrent edits or an interrupted copy leave no retained
// archive for the wrong content.
func (n *Node) StageExpected(ctx context.Context, key string, r io.Reader) error {
	if !ValidCID(key) {
		return errors.New("invalid staged CID")
	}
	_, err := n.stage(ctx, r, key)
	return err
}

func (n *Node) stage(ctx context.Context, r io.Reader, want string) (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	tmp := filepath.Join(n.staging, ".building-"+hex.EncodeToString(nonce[:]))
	lock, err := lockBuild(tmp)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	defer f.Close()
	placeholder, err := cid.Prefix{Version: 1, Codec: cid.Raw, MhType: 0x12, MhLength: 32}.Sum(nil)
	if err != nil {
		return "", err
	}
	dst, err := blockstore.OpenReadWriteFile(f, []cid.Cid{placeholder}, car.UseWholeCIDs(true))
	if err != nil {
		return "", err
	}
	defer dst.Discard()
	writes := &blocksForFile{ctx: ctx, addBlock: func(ctx context.Context, nd format.Node) error { return dst.Put(ctx, nd) }}
	key, err := importFile(ctx, writes, r)
	if err != nil {
		return "", err
	}
	if want != "" && key != want {
		return "", fmt.Errorf("file content changed during staging: expected %s, read %s", want, key)
	}
	if err = dst.Finalize(); err != nil {
		return "", err
	}
	root, _ := cid.Decode(key)
	if err = car.ReplaceRootsInFile(tmp, []cid.Cid{root}); err != nil {
		return "", err
	}
	if err = f.Sync(); err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if err = os.Rename(tmp, n.stagePath(key)); err != nil {
		return "", err
	}
	return key, atomicfile.SyncDir(n.staging)
}

// openStage pins an inode for this reader. Replacing or dropping a staged CAR
// cannot invalidate an in-flight local read. Cache parsed indexes, never open
// files, so an ACK actually releases disk space after the last reader closes.
func (n *Node) openStage(key string) (*blockstore.ReadOnly, *os.File, error) {
	if !ValidCID(key) {
		return nil, nil, errors.New("invalid staged CID")
	}
	path := n.stagePath(key)
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (*blockstore.ReadOnly, *os.File, error) { f.Close(); return nil, nil, err }
	fi, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if !fi.Mode().IsRegular() {
		return fail(errors.New("invalid staging archive"))
	}
	cached, ok := n.stageCache.Get(key)
	if !ok || !os.SameFile(cached.info, fi) || cached.info.Size() != fi.Size() || !cached.info.ModTime().Equal(fi.ModTime()) {
		reader, err := car.NewReader(f)
		if err != nil {
			return fail(err)
		}
		roots, err := reader.Roots()
		if err != nil {
			return fail(err)
		}
		if len(roots) != 1 || roots[0].String() != key {
			return fail(errors.New("staging archive root mismatch"))
		}
		ir, err := reader.IndexReader()
		if err != nil {
			return fail(err)
		}
		if ir == nil {
			return fail(errors.New("staging archive missing index"))
		}
		idx, err := index.ReadFrom(ir)
		if err != nil {
			return fail(err)
		}
		cached = indexedArchive{fi, idx}
		n.stageCache.Add(key, cached)
	}
	st, err := blockstore.NewReadOnly(f, cached.index, car.UseWholeCIDs(true), car.MaxAllowedSectionSize(maxBlockSize+128))
	if err != nil {
		return fail(err)
	}
	return st, f, nil
}

func (n *Node) VerifyStage(ctx context.Context, key string) error {
	st, f, err := n.openStage(key)
	if err != nil {
		return err
	}
	defer f.Close()
	defer st.Close()
	return writeFile(ctx, key, io.Discard, &blocksForFile{ctx: ctx, archive: st})
}

func (n *Node) DropStage(ctx context.Context, key string) error {
	if !ValidCID(key) {
		return errors.New("invalid staged CID")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := os.Remove(n.stagePath(key))
	n.stageCache.Remove(key)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return atomicfile.SyncDir(n.staging)
}

func (n *Node) archiveBlock(ctx context.Context, root string, c cid.Cid) ([]byte, error) {
	st, f, err := n.openStage(root)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	defer st.Close()
	b, err := readArchiveBlock(ctx, st, c)
	if format.IsNotFound(err) {
		return nil, os.ErrNotExist
	}
	return b, err
}

func readArchiveBlock(ctx context.Context, st *blockstore.ReadOnly, c cid.Cid) ([]byte, error) {
	block, err := st.Get(ctx, c)
	if err != nil {
		return nil, err
	}
	b := block.RawData()
	return b, checked(c, b)
}

// New peers include the file root when reading a raw block. The fallback
// supports the original gateway API, including unmodified 0.1.1 receivers.
func (n *Node) servedBlock(ctx context.Context, c cid.Cid, root string) ([]byte, error) {
	b, err := n.localBlock(c)
	if err == nil {
		return b, nil
	}
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errCorrupt) {
		return nil, err
	}
	return n.retainedBlock(ctx, c, root)
}

func (n *Node) retainedBlock(ctx context.Context, c cid.Cid, root string) ([]byte, error) {
	blockKey := c.String()
	if root != "" && root != blockKey {
		if !ValidCID(root) {
			return nil, errors.New("invalid block root")
		}
		if b, err := n.archiveBlock(ctx, root, c); !errors.Is(err, os.ErrNotExist) {
			return b, err
		}
	}
	if b, err := n.archiveBlock(ctx, blockKey, c); !errors.Is(err, os.ErrNotExist) {
		return b, err
	}
	entries, err := os.ReadDir(n.staging)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key, ok := strings.CutSuffix(e.Name(), ".car")
		if !ok || !ValidCID(key) || key == root || key == blockKey {
			continue
		}
		b, err := n.archiveBlock(ctx, key, c)
		if err == nil {
			return b, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read staged %s: %w", key, err)
		}
	}
	return nil, os.ErrNotExist
}
