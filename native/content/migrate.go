package content

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/UberDever/muh-disk/native/internal/atomicfile"
	"github.com/ipfs/go-cid"
	"github.com/ipld/go-car/v2/blockstore"
)

// MigrateLegacyStages separates 0.1.1's outgoing copies from its mixed block
// store. Run before admitting repository work. outgoing identifies versions
// actually originated on this device. preserve names ordinary roots, including
// incoming jobs (even partial downloads) and published/received Git packs.
//
// All complete outgoing archives become durable before any legacy block is
// unlinked. Blocks outside these DAGs are untouched. Blocks shared with a
// preserved root or any other DAG in the global store stay there. Each phase
// can be retried after interruption.
func (n *Node) MigrateLegacyStages(ctx context.Context, outgoing, preserve []string) error {
	if len(outgoing) == 0 {
		return nil
	}
	candidates := make(map[cid.Cid][]cid.Cid)
	keep := make(map[cid.Cid]bool)
	for _, s := range preserve {
		id, ok := parseCID(s)
		if !ok {
			return fmt.Errorf("invalid preserved CID %q", s)
		}
		keep[id] = true
	}
	for _, s := range outgoing {
		if err := ctx.Err(); err != nil {
			return err
		}
		id, ok := parseCID(s)
		if !ok {
			return fmt.Errorf("invalid outgoing CID %q", s)
		}
		has, err := n.HasStage(s)
		if err != nil {
			return err
		}
		if !has {
			err = n.copyLegacyStage(ctx, s)
			if errors.Is(err, os.ErrNotExist) {
				// An incomplete old copy isn't a durable replacement. Protect
				// every available descendant until it can be recovered.
				keep[id] = true
				continue
			}
			if err != nil {
				return err
			}
		}
		if err := n.VerifyStage(ctx, s); err != nil {
			return fmt.Errorf("verify migrated stage %s: %w", s, err)
		}
		if err := n.stageLinks(ctx, s, id, candidates); err != nil {
			return err
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	// Every unconverted protobuf node can own descendants in a converted
	// DAG. Scanning links also protects reachable history and partially
	// downloaded DAGs whose roots the caller doesn't know.
	err := filepath.WalkDir(string(n.diskBlocks), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		id, ok := parseCID(d.Name())
		if !ok || id.Type() == cid.Raw {
			return nil
		}
		if _, ok := candidates[id]; ok {
			return nil
		}
		raw, err := n.localBlock(id)
		if err != nil {
			return err
		}
		children, err := links(id, raw)
		if err != nil {
			return err
		}
		for _, c := range children {
			if _, ok := candidates[c]; ok {
				keep[c] = true
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	pending := make([]cid.Cid, 0, len(keep))
	for id := range keep {
		pending = append(pending, id)
	}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, child := range candidates[id] {
			if !keep[child] {
				keep[child] = true
				pending = append(pending, child)
			}
		}
	}
	touched := make(map[string]bool)
	for id := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		if keep[id] {
			continue
		}
		path := n.blockPath(id)
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		touched[filepath.Dir(path)] = true
	}
	for dir := range touched {
		if err := atomicfile.SyncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

func (n *Node) copyLegacyStage(ctx context.Context, key string) error {
	r, w := io.Pipe()
	go func() {
		err := writeFile(ctx, key, w, &blocksForFile{ctx: ctx, node: n})
		w.CloseWithError(err)
	}()
	err := n.StageExpected(ctx, key, r)
	r.CloseWithError(err)
	return err
}

func links(id cid.Cid, data []byte) ([]cid.Cid, error) {
	nd, err := decodeBlock(id, data)
	if err != nil {
		return nil, err
	}
	out := make([]cid.Cid, 0, len(nd.Links()))
	for _, link := range nd.Links() {
		if !validCID(link.Cid) {
			return nil, errors.New("invalid linked block in legacy store")
		}
		out = append(out, link.Cid)
	}
	return out, nil
}

func (n *Node) stageLinks(ctx context.Context, key string, root cid.Cid, graph map[cid.Cid][]cid.Cid) error {
	st, f, err := n.openStage(key)
	if err != nil {
		return err
	}
	defer f.Close()
	defer st.Close()
	return collectLinks(ctx, st, root, graph)
}

func collectLinks(ctx context.Context, st *blockstore.ReadOnly, root cid.Cid, graph map[cid.Cid][]cid.Cid) error {
	pending := []cid.Cid{root}
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if _, ok := graph[id]; ok {
			continue
		}
		if id.Type() == cid.Raw {
			graph[id] = nil
			continue
		}
		block, err := st.Get(ctx, id)
		if err != nil {
			return err
		}
		children, err := links(id, block.RawData())
		if err != nil {
			return err
		}
		graph[id] = children
		pending = append(pending, children...)
	}
	return nil
}
