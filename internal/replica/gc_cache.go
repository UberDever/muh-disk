package replica

import (
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/UberDever/muh-disk/internal/gitdb"
	"github.com/ipfs/go-cid"
	mh "github.com/multiformats/go-multihash"
)

type gcCache struct {
	root, dir *os.Root
	prefix    string
	blocks    bool
	entries   []fs.DirEntry
}

func closeGCCaches(caches []gcCache) {
	for _, c := range caches {
		c.dir.Close()
	}
}

// Both the private pre-migration store and preview 4's shared metadata can
// hold the only available copy. Inspect only their recognized cache directories.
func openGCCaches(private, work *os.Root) ([]gcCache, error) {
	var caches []gcCache
	for _, root := range []*os.Root{private, work} {
		if root == nil {
			continue
		}
		for _, kind := range []string{"files", "blocks"} {
			prefix := kind
			if root == work {
				prefix = path.Join(".muh-disk", kind)
			}
			dir, err := gcDirectory(root, prefix)
			if os.IsNotExist(err) || changedFileType(err) {
				continue
			}
			if err != nil {
				closeGCCaches(caches)
				return nil, err
			}
			entries, err := fs.ReadDir(dir.FS(), ".")
			if err != nil {
				dir.Close()
				closeGCCaches(caches)
				return nil, err
			}
			caches = append(caches, gcCache{root, dir, prefix, kind == "blocks", entries})
		}
	}
	return caches, nil
}

func gcFileName(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

type gcReachable struct {
	paths, files, blocks map[string]bool
}

func (r *Repo) gcReachable(work *os.Root, caches []gcCache, baseline map[string]string) (gcReachable, error) {
	live := gcReachable{map[string]bool{}, map[string]bool{}, map[string]bool{}}
	manifests := make(map[string]bool)
	markChunks := false
	for _, c := range caches {
		if len(c.entries) > 0 && (c.blocks || work != nil) {
			markChunks = true
		}
	}
	for _, v := range baseline {
		if strings.HasPrefix(v, retiredPrefix) {
			markChunks = true
			break
		}
	}
	mark := func(p string, data []byte) error {
		n, blob, err := r.parseNode(p, data)
		if err != nil || !blob {
			return err
		}
		live.files[n.SHA256] = true
		if !markChunks || manifests[n.Manifest] {
			return nil
		}
		raw := r.gcManifest(work, caches, p, n)
		chunks, err := manifestChunks(raw, n.Size)
		if err != nil {
			return fmt.Errorf("cannot mark the live chunk manifest for %s: %w", p, err)
		}
		live.blocks[n.Manifest] = true
		manifests[n.Manifest] = true
		for _, chunk := range chunks {
			live.blocks[chunk] = true
		}
		return nil
	}
	err := r.db.Walk("HEAD", nil, func(p string, _ gitdb.ObjectID, read func() ([]byte, error)) error {
		data, e := read()
		if e != nil {
			return e
		}
		live.paths[p] = true
		return mark(p, data)
	})
	if err != nil {
		return live, err
	}
	for p, d := range r.drafts {
		live.paths[p] = true
		if !d.Remove {
			if err := mark(p, d.Data); err != nil {
				return live, err
			}
		}
	}
	return live, nil
}

// An editor may have changed a HEAD or draft file since its checkpoint. The
// serving index can still assemble it from matching ranges in other photos.
// Retain a locator and its bytes if GC would remove the last such source.
func (r *Repo) protectChunkSources(work *os.Root, caches []gcCache, baseline map[string]string, live gcReachable) {
	whole, blocks := make(map[string][]*os.Root), make(map[string][]*os.Root)
	for _, c := range caches {
		objects := whole
		if c.blocks {
			objects = blocks
		}
		for _, e := range c.entries {
			if e.Type().IsRegular() {
				objects[e.Name()] = append(objects[e.Name()], c.dir)
			}
		}
	}
	kept := func(p string) bool {
		hash, retired := strings.CutPrefix(baseline[p], retiredPrefix)
		return !retired || live.paths[p] || live.files[hash]
	}
	hasChunk := func(dir *os.Root, name string, at location, id string) bool {
		f, err := openRegular(dir, name)
		return err == nil && readChunk(f, at, id) != nil
	}
	for id := range live.blocks {
		manifests, offsets := r.index.sources(id)
		var keepPath, keepHash string
		available, atRisk := false, false
		for _, p := range manifests {
			if kept(p) {
				available = true
				break
			}
			keepPath, atRisk = p, true
		}
		for _, at := range offsets {
			if !kept(at.path) || len(whole[at.hash]) > 0 && !live.files[at.hash] {
				atRisk = true
				break
			}
		}
		if available || !atRisk {
			continue
		}
		for _, dir := range blocks[id] {
			if f, err := openRegular(dir, id); err == nil {
				b, err := readLimit(f, manifestLimit)
				f.Close()
				if err == nil && blockID(b) == id {
					available = true
					break
				}
			}
		}
		for _, at := range offsets {
			if available {
				break
			}
			if hasChunk(work, at.path, at, id) {
				if kept(at.path) {
					available = true
					break
				}
				keepPath, keepHash = at.path, ""
			}
			for _, dir := range whole[at.hash] {
				if hasChunk(dir, at.hash, at, id) {
					if kept(at.path) && live.files[at.hash] {
						available = true
						break
					}
					keepPath, keepHash = at.path, at.hash
				}
			}
		}
		if !available && keepPath != "" {
			live.paths[keepPath] = true
			if keepHash != "" {
				live.files[keepHash] = true
			}
			r.event("detail", "Kept local source for a referenced chunk · "+keepPath)
		}
	}
}

func (r *Repo) gcManifest(work *os.Root, caches []gcCache, p string, n Node) []byte {
	if r.index != nil {
		if raw, _ := r.index.lookup(n.Manifest); raw != nil {
			return raw
		}
	}
	for _, c := range caches {
		if c.blocks {
			if f, err := openRegular(c.dir, n.Manifest); err == nil {
				raw, err := readLimit(f, manifestLimit)
				f.Close()
				if err == nil && blockID(raw) == n.Manifest {
					return raw
				}
			}
		}
	}
	// Some upgraded repositories have only the assembled file. Verify its
	// content and recover the original ordered chunk list in memory.
	fromFile := func(root *os.Root, name string) []byte {
		f, err := openRegular(root, name)
		if err != nil {
			return nil
		}
		defer f.Close()
		got, raw, err := r.describeBlob(p, f, "")
		if err == nil && got == n {
			return raw
		}
		return nil
	}
	if work != nil {
		if raw := fromFile(work, p); raw != nil {
			return raw
		}
	}
	for _, c := range caches {
		if !c.blocks {
			if raw := fromFile(c.dir, n.SHA256); raw != nil {
				return raw
			}
		}
	}
	return nil
}

func sweepGCCaches(caches []gcCache, live gcReachable, counts *gcCounts) error {
	for _, c := range caches {
		for _, entry := range c.entries {
			if !entry.Type().IsRegular() {
				continue
			}
			id := entry.Name()
			hash := id
			if c.blocks {
				if live.blocks[id] || !validID(id) {
					continue
				}
				key, _ := cid.Decode(id)
				sum, _ := mh.Decode(key.Hash())
				hash = hex.EncodeToString(sum.Digest)
			} else if live.files[id] || !gcFileName(id) {
				continue
			}
			st, err := removeVerified(c.root, path.Join(c.prefix, id), hash)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			if st != nil {
				counts.bytes += st.Size()
				if c.blocks {
					counts.blocks++
				} else {
					counts.files++
				}
			}
		}
	}
	return nil
}
