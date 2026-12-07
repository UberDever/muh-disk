package catalog

import (
	"context"
	"errors"
	"os"
	"path"
	"slices"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
)

// Changes describes prospective commit input without writing to Git, staging
// content blocks, approving removals, or changing the transfer queue.
func Changes(ctx context.Context, root string, rules Rules) ([]string, error) {
	files, err := collect(root)
	if err != nil {
		return nil, err
	}
	tracked, err := gitstore.ChangedTracked(root)
	if err != nil {
		return nil, err
	}
	blobs, err := List(root)
	if err != nil {
		return nil, err
	}
	committed := map[string]Blob{}
	for _, b := range blobs {
		committed[b.Path] = b
	}
	var lines []string
	for p := range files.local {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var status string
		switch {
		case files.deleted[p]:
			status = "restored"
		case files.blobs[p].Path != "":
			status, err = reviewBlob(ctx, root, files.blobs[p], committed[p], rules)
			if err != nil {
				return nil, err
			}
		case files.small[p]:
			status = tracked[p]
			if status == "" {
				f, external, err := reviewFile(root, p, rules)
				if err != nil {
					return nil, err
				}
				f.Close()
				if external {
					status = "modified"
				}
			}
		default:
			status = "added"
		}
		if status != "" {
			lines = append(lines, status+"\t"+p)
		}
	}
	for p := range files.small {
		if files.missing(p) {
			lines = append(lines, "missing\t"+p)
		}
	}
	for p := range files.blobs {
		if files.missing(p) && !files.small[p] {
			lines = append(lines, "missing\t"+p)
		}
	}
	slices.Sort(lines)
	return lines, nil
}

func reviewBlob(ctx context.Context, root string, working, committed Blob, rules Rules) (string, error) {
	if committed.Path == "" {
		return "added", nil
	}
	if working != committed {
		return "modified", nil
	}
	f, external, err := reviewFile(root, working.Path, rules)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if !external {
		return "modified", nil
	}
	cid, err := content.Hash(ctx, f)
	if err != nil || cid == committed.CID {
		return "", err
	}
	baseline, err := readRecord(root, path.Join(baselines, key(working.Path)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if string(baseline) == cid {
		// The catalog advanced on a peer while this copy stayed unchanged.
		return "", nil
	}
	return "modified", nil
}

func reviewFile(root, p string, rules Rules) (*os.File, bool, error) {
	d, err := openDir(root, path.Dir(p), false)
	if err != nil {
		return nil, false, err
	}
	defer d.Close()
	f, err := openRegular(d, path.Base(p))
	if err != nil {
		return nil, false, err
	}
	stat, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, false, err
	}
	external, err := rules.external(p, f, stat.Size())
	if err != nil {
		f.Close()
		return nil, false, err
	}
	return f, external, nil
}
