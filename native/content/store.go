// Package content imports files as standard UnixFS DAGs and exchanges their
// immutable blocks between explicitly paired devices.
package content

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	chunker "github.com/ipfs/boxo/chunker"
	dag "github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/boxo/ipld/unixfs/importer/balanced"
	"github.com/ipfs/boxo/ipld/unixfs/importer/helpers"
	unixio "github.com/ipfs/boxo/ipld/unixfs/io"
	blocks "github.com/ipfs/go-block-format"
	"github.com/ipfs/go-cid"
	format "github.com/ipfs/go-ipld-format"
	mh "github.com/multiformats/go-multihash"
)

const chunkSize = 256 << 10
const maxBlockSize = 1 << 20

func ValidCID(s string) bool {
	c, err := cid.Decode(s)
	return err == nil && validCID(c) && c.String() == s
}

func validCID(c cid.Cid) bool {
	if !c.Defined() {
		return false
	}
	p := c.Prefix()
	return p.Version == 1 && (p.Codec == cid.Raw || p.Codec == cid.DagProtobuf) && p.MhType == mh.SHA2_256 && p.MhLength == 32
}

// blocksForFile adapts the UnixFS importer's DAG service to the repo-owned
// immutable block store. A nil node computes the CID without retaining blocks.
type blocksForFile struct {
	ctx   context.Context
	node  *Node
	peers []Peer
}

func (n *Node) Add(ctx context.Context, r io.Reader) (string, error) {
	return importFile(ctx, n, r)
}

func Hash(ctx context.Context, r io.Reader) (string, error) {
	return importFile(ctx, nil, r)
}

func importFile(ctx context.Context, n *Node, r io.Reader) (string, error) {
	store := &blocksForFile{ctx: ctx, node: n}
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
	if !ValidCID(key) {
		return errors.New("invalid UnixFS CID")
	}
	c, _ := cid.Decode(key)
	store := &blocksForFile{ctx: ctx, node: n, peers: peers}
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
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validCID(c) {
		return nil, errors.New("unsupported linked CID")
	}
	data, err := s.node.localBlock(c)
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errCorrupt) {
		return nil, err
	}
	if err != nil {
		for _, p := range s.peers {
			data, err = s.node.fetchBlock(ctx, p, c)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				continue
			}
			if err = s.node.keepBlock(c, data); err != nil {
				return nil, err
			}
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("block %s unavailable: %w", c, err)
	}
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

func (n *Node) blockPath(c cid.Cid) string {
	s := c.String()
	return filepath.Join(n.blocks, s[len(s)-3:len(s)-1], s)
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

func (n *Node) localBlock(c cid.Cid) ([]byte, error) {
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

func (n *Node) keepBlock(c cid.Cid, data []byte) error {
	if err := checked(c, data); err != nil {
		return err
	}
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
	f, err := os.CreateTemp(dir, ".block-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = io.Copy(f, bytes.NewReader(data)); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
