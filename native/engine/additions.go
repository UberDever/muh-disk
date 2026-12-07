package engine

import (
	"context"
	"io"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/gitstore"
)

// Scheduled operations run under the repository's existing serialization lock.
func (e *Engine) commitAdditions(ctx context.Context) error {
	s := e.view()
	applied := make(map[string]string, len(s.Peers))
	for _, p := range s.Peers {
		applied[p.ID] = s.Applied[p.ID]
	}
	return catalog.CommitAdditions(ctx, e.root, e.node, s.Rules, applied)
}

func (e *Engine) integrateScheduled(ctx context.Context, peer, tip string, r io.Reader) error {
	filter, err := catalog.ScheduledFilter(ctx, e.root)
	if err != nil {
		return err
	}
	return gitstore.IntegrateScheduled(e.root, peer, tip, r, filter)
}
