// Package content imports files as standard UnixFS DAGs and exchanges their
// immutable blocks between explicitly paired devices.
package content

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/UberDever/muh-disk/native/internal/atomicfile"
	chunker "github.com/ipfs/boxo/chunker"
	dag "github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/boxo/ipld/unixfs/importer/balanced"
	"github.com/ipfs/boxo/ipld/unixfs/importer/helpers"
	unixio "github.com/ipfs/boxo/ipld/unixfs/io"
	blocks "github.com/ipfs/go-block-format"
	"github.com/ipfs/go-cid"
	format "github.com/ipfs/go-ipld-format"
	"github.com/ipld/go-car/v2/blockstore"
	mh "github.com/multiformats/go-multihash"
)

const chunkSize = 256 << 10
const maxBlockSize = 1 << 20

func ValidCID(s string) bool {
	_, ok := parseCID(s)
	return ok
}

func parseCID(s string) (cid.Cid, bool) {
	c, err := cid.Decode(s)
	return c, err == nil && validCID(c) && c.String() == s
}

func validCID(c cid.Cid) bool {
	if !c.Defined() {
		return false
	}
	p := c.Prefix()
	return p.Version == 1 && (p.Codec == cid.Raw || p.Codec == cid.DagProtobuf) && p.MhType == mh.SHA2_256 && p.MhLength == 32
}

type sourceReporterKey struct{}

// WithSourceReporter reports each peer that actually supplied a verified
// block once per file, including peers used after a transfer falls back.
func WithSourceReporter(ctx context.Context, report func(Peer)) context.Context {
	return context.WithValue(ctx, sourceReporterKey{}, report)
}

// blocksForFile adapts the UnixFS importer's DAG service to the repo-owned
// immutable block store. A nil node computes the CID without retaining blocks.
type blocksForFile struct {
	ctx          context.Context
	node         *Node
	peers        []Peer
	reportSource func(Peer)
	sourceSeen   []sync.Once
	preferred    atomic.Int64 // last peer to supply a verified block for this file
	root         string
	cache        diskBlocks
	// Boxo prefetches links on goroutines. Keep them out of a transfer's
	// block directory once its owning reader has finished or cancelled.
	life     sync.RWMutex
	closed   bool
	archive  *blockstore.ReadOnly
	addBlock func(context.Context, format.Node) error
}

func (n *Node) Add(ctx context.Context, r io.Reader) (string, error) {
	return importFile(ctx, &blocksForFile{ctx: ctx, node: n}, r)
}

func Hash(ctx context.Context, r io.Reader) (string, error) {
	return importFile(ctx, &blocksForFile{ctx: ctx}, r)
}

func importFile(ctx context.Context, store *blocksForFile, r io.Reader) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	params := helpers.DagBuilderParams{
		Dagserv:    store,
		Maxlinks:   helpers.DefaultLinksPerBlock,
		RawLeaves:  true,
		CidBuilder: cid.V1Builder{Codec: cid.DagProtobuf, MhType: mh.SHA2_256},
	}
	builder, err := params.New(chunker.NewSizeSplitter(r, chunkSize))
	if err != nil {
		return "", err
	}
	root, err := balanced.Layout(builder)
	if err != nil {
		return "", err
	}
	return root.Cid().String(), nil
}

func (n *Node) Write(ctx context.Context, key string, w io.Writer, peers []Peer) error {
	return n.writeWithCache(ctx, key, w, peers, n.diskBlocks)
}

func (n *Node) writeWithCache(ctx context.Context, key string, w io.Writer, peers []Peer, cache diskBlocks) error {
	if !ValidCID(key) {
		return errors.New("invalid UnixFS CID")
	}
	store := &blocksForFile{ctx: ctx, node: n, peers: peers, root: key, cache: cache}
	if report, ok := ctx.Value(sourceReporterKey{}).(func(Peer)); ok && report != nil {
		store.reportSource = report
		store.sourceSeen = make([]sync.Once, len(peers))
	}
	staged, file, err := n.openStage(key)
	if err == nil {
		defer file.Close()
		defer staged.Close()
		store.archive = staged
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeFile(ctx, key, w, store)
}

func writeFile(ctx context.Context, key string, w io.Writer, store *blocksForFile) error {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		store.life.Lock()
		store.closed = true
		store.life.Unlock()
	}()
	c, _ := cid.Decode(key)
	root, err := store.Get(ctx, c)
	if err != nil {
		return err
	}
	reader, err := unixio.NewDagReader(ctx, root, store)
	if err != nil {
		return err
	}
	defer reader.Close()
	written, err := io.Copy(w, reader)
	if err == nil && uint64(written) != reader.Size() {
		return errors.New("UnixFS file size mismatch")
	}
	return err
}

func (s *blocksForFile) Add(ctx context.Context, nd format.Node) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.addBlock != nil {
		return s.addBlock(ctx, nd)
	}
	if s.node == nil {
		return nil
	}
	return s.node.keepBlock(nd.Cid(), nd.RawData())
}

func (s *blocksForFile) AddMany(ctx context.Context, nodes []format.Node) error {
	for _, nd := range nodes {
		if err := s.Add(ctx, nd); err != nil {
			return err
		}
	}
	return nil
}

func (s *blocksForFile) Remove(context.Context, cid.Cid) error {
	return errors.New("repository blocks are retained")
}
func (s *blocksForFile) RemoveMany(context.Context, []cid.Cid) error {
	return errors.New("repository blocks are retained")
}

func (s *blocksForFile) Get(ctx context.Context, c cid.Cid) (format.Node, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if s.closed {
		return nil, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validCID(c) {
		return nil, errors.New("unsupported linked CID")
	}
	if s.archive != nil {
		data, err := readArchiveBlock(ctx, s.archive, c)
		if err != nil {
			return nil, err
		}
		return decodeBlock(c, data)
	}
	cache := s.cache
	if cache == "" {
		cache = s.node.diskBlocks
	}
	data, err := cache.localBlock(c)
	if cache != s.node.diskBlocks && (errors.Is(err, os.ErrNotExist) || errors.Is(err, errCorrupt)) {
		data, err = s.node.localBlock(c)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errCorrupt) {
		return nil, err
	}
	if err != nil {
		start := int(s.preferred.Load())
		for offset := range s.peers {
			index := (start + offset) % len(s.peers)
			data, err = s.node.fetchBlock(ctx, s.peers[index], c, s.root)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				err = fmt.Errorf("receive from %s: %w", s.peers[index].Label(), err)
				continue
			}
			if s.reportSource != nil {
				s.sourceSeen[index].Do(func() { s.reportSource(s.peers[index]) })
			}
			s.preferred.Store(int64(index))
			if err = cache.keepVerifiedBlock(c, data); err != nil {
				return nil, err
			}
			break
		}
	}
	if err != nil && s.root != "" && ctx.Err() == nil {
		// The CID can also name an interior block in another retained file.
		// Legacy migration leaves root unset to inspect only ordinary blocks.
		staged, stageErr := s.node.retainedBlock(ctx, c, s.root)
		if stageErr == nil {
			data = staged
			err = nil
			if len(s.peers) != 0 {
				err = cache.keepVerifiedBlock(c, data)
			}
		} else if !errors.Is(stageErr, os.ErrNotExist) {
			return nil, stageErr
		}
	}
	if err != nil {
		return nil, fmt.Errorf("block %s unavailable: %w", c, err)
	}
	return decodeBlock(c, data)
}

func decodeBlock(c cid.Cid, data []byte) (format.Node, error) {
	block, err := blocks.NewBlockWithCid(data, c)
	if err != nil {
		return nil, err
	}
	if c.Type() == cid.Raw {
		return dag.DecodeRawBlock(block)
	}
	return dag.DecodeProtobufBlock(block)
}

func (s *blocksForFile) GetMany(ctx context.Context, ids []cid.Cid) <-chan *format.NodeOption {
	out := make(chan *format.NodeOption)
	go func() {
		defer close(out)
		for _, id := range ids {
			nd, err := s.Get(ctx, id)
			select {
			case <-ctx.Done():
				return
			case out <- &format.NodeOption{Node: nd, Err: err}:
			}
			if err != nil {
				return
			}
		}
	}()
	return out
}

var errCorrupt = errors.New("block content does not match CID")

type diskBlocks string

func (n diskBlocks) blockPath(c cid.Cid) string {
	s := c.String()
	return filepath.Join(string(n), s[len(s)-3:len(s)-1], s)
}

func checked(c cid.Cid, data []byte) error {
	if len(data) > maxBlockSize {
		return errCorrupt
	}
	actual, err := c.Prefix().Sum(data)
	if err != nil {
		return err
	}
	if !actual.Equals(c) {
		return errCorrupt
	}
	return nil
}

func (n diskBlocks) localBlock(c cid.Cid) ([]byte, error) {
	f, err := os.Open(n.blockPath(c))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBlockSize+1))
	if err != nil {
		return nil, err
	}
	return data, checked(c, data)
}

func (n diskBlocks) keepBlock(c cid.Cid, data []byte) error {
	if err := checked(c, data); err != nil {
		return err
	}
	return n.keepVerifiedBlock(c, data)
}

// keepVerifiedBlock persists bytes already checked against c.
func (n diskBlocks) keepVerifiedBlock(c cid.Cid, data []byte) error {
	path := n.blockPath(c)
	if _, err := n.localBlock(c); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errCorrupt) {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return atomicfile.Replace(path, data)
}
