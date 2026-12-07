package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/UberDever/muh-disk/native/catalog"
)

// ListBlobs returns committed pointers for the receive screen and CLI. The
// pending view checks local paths, including ones with historical receipts.
func (e *Engine) ListBlobs(ctx context.Context, tag string) ([]catalog.Blob, error) {
	if tag != "" && tag != "pending" && tag != "all" {
		return nil, fmt.Errorf("unknown blob tag %q; choose pending or all", tag)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := e.CheckIdentity(); err != nil {
		return nil, err
	}
	if e.view().Detached {
		return nil, ErrDetached
	}
	blobs, err := catalog.List(e.root)
	if err != nil || tag == "all" {
		return blobs, err
	}
	return pendingBlobs(ctx, e.root, blobs)
}

func pendingBlobs(ctx context.Context, root string, blobs []catalog.Blob) ([]catalog.Blob, error) {
	var pending []catalog.Blob
	for _, b := range blobs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		missing, err := freshDestination(root, b.Path)
		if err != nil {
			return nil, err
		}
		if missing {
			pending = append(pending, b)
		}
	}
	return pending, nil
}

func (e *Engine) blobList(ctx context.Context, args []string) (string, error) {
	tag := "pending"
	switch {
	case len(args) == 0:
	case len(args) == 2 && args[0] == "--tag" && args[1] != "":
		tag = args[1]
	case len(args) == 1 && strings.HasPrefix(args[0], "--tag=") && args[0] != "--tag=":
		tag = strings.TrimPrefix(args[0], "--tag=")
	default:
		return "", errors.New("expected blob list [--tag pending|all]")
	}
	blobs, err := e.ListBlobs(ctx, tag)
	if err != nil {
		return "", err
	}
	if len(blobs) == 0 {
		if tag == "all" {
			return "No committed blobs", nil
		}
		return "No pending blobs", nil
	}
	lines := make([]string, 0, len(blobs))
	for _, b := range blobs {
		lines = append(lines, fmt.Sprintf("%s\t%d\t%s", b.Path, b.Size, b.CID))
	}
	return strings.Join(lines, "\n"), nil
}
