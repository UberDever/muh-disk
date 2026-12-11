package replica

import (
	"os"
	"path/filepath"
	"strings"
)

// Ordinary checkout values are SHA-256 digests. The prefix remembers that
// this replica's owner committed the removal and kept the working bytes.
const retiredPrefix = "retired:"

func checkedOutHash(value string) string { return strings.TrimPrefix(value, retiredPrefix) }

// The caller serializes checkout and Git. Save the intent before publishing
// the removal. If publication fails, HEAD still protects the path and the
// next checkout of that version clears the prefix.
func (r *Repo) rememberRetired(blobs map[string]string) error {
	if len(blobs) == 0 {
		return nil
	}
	baseline, err := r.checkoutBaseline()
	if err != nil {
		return err
	}
	for p, hash := range blobs {
		baseline[p] = retiredPrefix + hash
	}
	return writeJSON(filepath.Join(r.Root, "checkout.json"), baseline)
}

// Preview 6 cleared the checkout digest after a local removal, but retained
// its locator and file. A locator alone can also belong to a never-committed
// addition. Recover only the last committed version at this exact path.
func (r *Repo) migrateLocalRemovals() error {
	if len(r.index.paths) == 0 {
		return nil
	}
	entries, err := r.db.Entries("HEAD")
	if err != nil {
		return err
	}
	baseline, err := r.checkoutBaseline()
	if err != nil {
		return err
	}
	var paths []string
	for p := range r.index.paths {
		_, tracked := entries[p]
		_, pending := r.drafts[p]
		if !tracked && !pending && baseline[p] == "" {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	previous, err := r.db.PreviousEntries(paths, 4096)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		return err
	}
	defer root.Close()
	retired := make(map[string]string)
	for p, data := range previous {
		n, blob, err := r.parseNode(p, data)
		f := r.index.paths[p] // Startup precedes all workers.
		if err != nil || !blob || f.Hash != n.SHA256 || f.Size != n.Size || f.manifest != n.Manifest {
			continue
		}
		// A stale locator for missing or edited bytes must never authorize
		// collection of a new file the owner creates here after upgrading.
		current, err := openRegular(root, p)
		if err != nil {
			continue
		}
		matches := matchesFile(current, n)
		current.Close()
		if matches {
			retired[p] = n.SHA256
		}
	}
	return r.rememberRetired(retired)
}
