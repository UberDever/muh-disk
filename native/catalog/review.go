package catalog

import (
	"context"
	"golang.org/x/sync/errgroup"
	"os"
	"path"
	"slices"

	"github.com/UberDever/muh-disk/native/gitstore"
)

// Changes describes prospective commit input without writing to Git, staging
// content blocks, approving removals, or changing the transfer queue.
func Changes(ctx context.Context, root string, rules Rules) ([]string, error) {
	cache := loadHashCache(root)
	files, err := collectContext(ctx, root, cache.clock)
	if err != nil {
		return nil, err
	}
	tracked, err := gitstore.ReviewTracked(root, cache.clock.Dev, cache.clock.Ctime, files.local)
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
	var media []Blob
	for p := range files.local {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var status string
		switch {
		case files.deleted[p]:
			status = "restored"
		case files.blobs[p].Path != "":
			media = append(media, files.blobs[p])
			continue
		case files.small[p]:
			status = tracked[p]
			if rules.Reclassify && status == "" {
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
	// Hash independent cache misses concurrently.
	group, scanCtx := errgroup.WithContext(ctx)
	group.SetLimit(scanConcurrency)
	results := make([]string, len(media))
	for i, b := range media {
		if scanCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			status, err := reviewBlob(scanCtx, root, b, committed[b.Path], rules, cache)
			if status != "" {
				results[i] = status + "\t" + b.Path
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, line := range results {
		if line != "" {
			lines = append(lines, line)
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
	cache.save(root, files.local)
	slices.Sort(lines)
	return lines, nil
}

func reviewBlob(ctx context.Context, root string, working, committed Blob, rules Rules, cache *hashCache) (string, error) {
	if committed.Path == "" {
		return "added", nil
	}
	if working != committed {
		return "modified", nil
	}
	dir, err := openDir(root, path.Dir(working.Path), false)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	name := path.Base(working.Path)
	id, err := statRegularAt(dir, name)
	if err != nil {
		return "", err
	}
	hit, ok := cache.get(working.Path, id)
	cid, external := hit.CID, true
	if !ok || rules.Reclassify {
		f, err := openRegular(dir, name)
		if err != nil {
			return "", err
		}
		defer f.Close()
		id, err = identify(f)
		if err != nil {
			return "", err
		}
		if rules.Reclassify {
			external, err = rules.external(working.Path, f, id.Size)
			if err != nil {
				return "", err
			}
		}
		cid, err = cache.hash(ctx, working.Path, f, id)
		if err != nil {
			return "", err
		}
	}
	change, err := compareBlob(root, working, cid)
	if err != nil {
		return "", err
	}
	switch change {
	case peerVersion:
		return "", nil
	case bothChanged:
		return "conflict", nil
	}
	if external && cid == committed.CID {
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
	if !rules.Reclassify {
		return f, true, nil
	}
	external, err := rules.external(p, f, stat.Size())
	if err != nil {
		f.Close()
		return nil, false, err
	}
	return f, external, nil
}
