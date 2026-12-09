package replica

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	sexpr "github.com/UberDever/muh-sexpr"
)

// One small record per visible path. The ordered manifest determines each
// chunk's offset. Its exact encoding is retained because peers request its CID.
type indexedFile struct {
	Path string
	Hash string
	Size int64
	Raw  []byte
	// Since is the first verified local presence of these bytes, in Unix seconds.
	// Older locators have no receipt date.
	Since int64

	manifest string
	chunks   []string
}

type location struct {
	path, hash string
	offset     int64
	size       int64
}

type blockIndex struct {
	mu        sync.RWMutex
	dir       string
	paths     map[string]*indexedFile
	manifests map[string]map[string]*indexedFile
	chunks    map[string]map[location]struct{}
}

func openBlockIndex(private string) (*blockIndex, error) {
	x := &blockIndex{
		dir: filepath.Join(private, "locators"), paths: make(map[string]*indexedFile),
		manifests: make(map[string]map[string]*indexedFile), chunks: make(map[string]map[location]struct{}),
	}
	if err := os.MkdirAll(x.dir, 0700); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(x.dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range files {
		if filepath.Ext(entry.Name()) != ".sexpr" {
			continue
		}
		f, err := os.Open(filepath.Join(x.dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		b, err := readLimit(f, 2*manifestLimit)
		f.Close()
		if err != nil {
			return nil, err
		}
		record, err := parseLocator(b)
		if err != nil || !safePath(record.Path) || digest([]byte(record.Path))+".sexpr" != entry.Name() {
			return nil, fmt.Errorf("invalid shared file locator %q", entry.Name())
		}
		if err := record.decode(); err != nil {
			return nil, err
		}
		x.add(record)
	}
	return x, nil
}

func parseLocator(b []byte) (*indexedFile, error) {
	v, err := sexpr.Parse(b)
	if err != nil || len(v) != 1 || v[0].Kind() != sexpr.ElementKindGroup || v[0].Sigil() != 'l' {
		return nil, errors.New("invalid file locator")
	}
	c := v[0].Children()
	if len(c) != 4 && len(c) != 5 {
		return nil, errors.New("invalid file locator fields")
	}
	for _, field := range c {
		if field.Kind() != sexpr.ElementKindChunk {
			return nil, errors.New("invalid file locator field")
		}
	}
	hash := string(c[1].Bytes())
	if _, err := hex.DecodeString(hash); err != nil || len(hash) != 64 {
		return nil, errors.New("invalid file locator hash")
	}
	size, err := strconv.ParseInt(string(c[2].Bytes()), 10, 64)
	if err != nil {
		return nil, err
	}
	var since int64
	if len(c) == 5 {
		since, err = strconv.ParseInt(string(c[4].Bytes()), 10, 64)
		if err != nil || since < 0 {
			return nil, errors.New("invalid local residence date")
		}
	}
	return &indexedFile{Path: string(c[0].Bytes()), Hash: hash, Size: size, Raw: c[3].Bytes(), Since: since}, nil
}

func (f *indexedFile) save(name string) error {
	var b bytes.Buffer
	enc := sexpr.NewEncoder(&b)
	enc.BeginGroupWithSigil('l')
	enc.Chunk([]byte(f.Path))
	enc.Chunk([]byte(f.Hash))
	enc.Chunk([]byte(strconv.FormatInt(f.Size, 10)))
	enc.Chunk(f.Raw)
	if f.Since != 0 {
		enc.Chunk([]byte(strconv.FormatInt(f.Since, 10)))
	}
	enc.EndGroup()
	if err := enc.Finish(); err != nil {
		return err
	}
	return atomicWrite(name, b.Bytes())
}

func manifestChunks(raw []byte, size int64) ([]string, error) {
	var ids []string
	if size < 0 || len(raw) > manifestLimit || json.Unmarshal(raw, &ids) != nil || ids == nil || int64(len(ids)) != size/chunkSize+boolInt(size%chunkSize != 0) {
		return nil, errors.New("invalid blob manifest or size")
	}
	for _, id := range ids {
		if !validID(id) {
			return nil, errors.New("invalid manifest block")
		}
	}
	return ids, nil
}

func (f *indexedFile) decode() error {
	ids, err := manifestChunks(f.Raw, f.Size)
	if err == nil {
		f.chunks, f.manifest = ids, blockID(f.Raw)
	}
	return err
}

func (f *indexedFile) at(i int) location {
	off := int64(i) * chunkSize
	return location{f.Path, f.Hash, off, min(int64(chunkSize), f.Size-off)}
}

func (x *blockIndex) add(f *indexedFile) {
	x.paths[f.Path] = f
	if x.manifests[f.manifest] == nil {
		x.manifests[f.manifest] = make(map[string]*indexedFile)
	}
	x.manifests[f.manifest][f.Path] = f
	for i, id := range f.chunks {
		if x.chunks[id] == nil {
			x.chunks[id] = make(map[location]struct{})
		}
		x.chunks[id][f.at(i)] = struct{}{}
	}
}

// Caller holds x.mu. Each location belongs to a specific path and version,
// even when several files or offsets have the same chunk.
func (x *blockIndex) drop(f *indexedFile) {
	delete(x.paths, f.Path)
	delete(x.manifests[f.manifest], f.Path)
	if len(x.manifests[f.manifest]) == 0 {
		delete(x.manifests, f.manifest)
	}
	for i, id := range f.chunks {
		delete(x.chunks[id], f.at(i))
		if len(x.chunks[id]) == 0 {
			delete(x.chunks, id)
		}
	}
}

func (x *blockIndex) forget(p, hash string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	f := x.paths[p]
	if f == nil || f.Hash != hash {
		return nil
	}
	if err := os.Remove(filepath.Join(x.dir, digest([]byte(p))+".sexpr")); err != nil && !os.IsNotExist(err) {
		return err
	}
	x.drop(f)
	return nil
}

func (x *blockIndex) residentSince(p string, n Node) int64 {
	x.mu.RLock()
	defer x.mu.RUnlock()
	f := x.paths[p]
	if f != nil && f.Size == n.Size && f.Hash == n.SHA256 && f.manifest == n.Manifest {
		return f.Since
	}
	return 0
}

// Losing the last local copy ends its residence even if the transfer index can
// still use this locator's chunk list. Persist that before installing new bytes.
func (x *blockIndex) forgetResidence(p, hash string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	f := x.paths[p]
	if f == nil || f.Hash != hash || f.Since == 0 {
		return nil
	}
	next := *f
	next.Since = 0
	if err := next.save(filepath.Join(x.dir, digest([]byte(p))+".sexpr")); err != nil {
		return err
	}
	f.Since = 0
	return nil
}

func (x *blockIndex) record(p string, n Node, raw []byte, since int64) error {
	f := &indexedFile{Path: p, Hash: n.SHA256, Size: n.Size, Raw: raw, Since: since}
	if err := f.decode(); err != nil {
		return err
	}
	if f.manifest != n.Manifest {
		return errors.New("blob manifest hash mismatch")
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	old := x.paths[p]
	if old != nil && old.manifest == n.Manifest && old.Size == n.Size && old.Hash == n.SHA256 && old.Since > 0 {
		return nil
	}
	if err := f.save(filepath.Join(x.dir, digest([]byte(p))+".sexpr")); err != nil {
		return err
	}
	if old != nil {
		x.drop(old)
	}
	x.add(f)
	return nil
}

func (x *blockIndex) otherPaths(p, manifest string) []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var out []string
	for name := range x.manifests[manifest] {
		if name != p {
			out = append(out, name)
		}
	}
	return out
}

func (x *blockIndex) lookup(id string) ([]byte, []location) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, f := range x.manifests[id] {
		return f.Raw, nil
	}
	var out []location
	for l := range x.chunks[id] {
		out = append(out, l)
	}
	return nil, out
}

// Unlike a single read, GC needs to consider both ways this CID can be
// served: the raw manifest stored in a locator and verified file ranges.
func (x *blockIndex) sources(id string) (manifests []string, offsets []location) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for p := range x.manifests[id] {
		manifests = append(manifests, p)
	}
	for at := range x.chunks[id] {
		offsets = append(offsets, at)
	}
	return manifests, offsets
}

// Shared repositories can still have payloads in either legacy cache. Only
// owner-requested GC reclaims objects that have left the live registry/review.
func (r *Repo) oldStores() []string {
	if r.Folder != "" && r.Root != r.store {
		return []string{r.store, r.Root}
	}
	return []string{r.store}
}

func readChunk(f *os.File, at location, want string) []byte {
	defer f.Close()
	b := make([]byte, at.size)
	if _, err := f.ReadAt(b, at.offset); err == nil && blockID(b) == want {
		return b
	}
	return nil
}

func (r *Repo) localBlock(id string, limit int64) ([]byte, error) {
	if err := r.prepareIndex(); err != nil {
		return nil, err
	}
	if r.index != nil {
		raw, offsets := r.index.lookup(id)
		if raw != nil && int64(len(raw)) <= limit {
			return raw, nil
		}
		if len(offsets) != 0 {
			root, err := os.OpenRoot(r.Folder)
			if err != nil {
				return nil, err
			}
			defer root.Close()
			for _, at := range offsets {
				if at.size > limit {
					continue
				}
				if f, err := openRegular(root, at.path); err == nil {
					if b := readChunk(f, at, id); b != nil {
						return b, nil
					}
				}
				// A preview 4 install can still own the only assembled copy
				// of this historical hash after the visible path changes.
				for _, store := range r.oldStores() {
					if f, err := os.Open(filepath.Join(store, "files", at.hash)); err == nil {
						if b := readChunk(f, at, id); b != nil {
							return b, nil
						}
					}
				}
			}
		}
	}
	for _, store := range r.oldStores() {
		f, err := os.Open(filepath.Join(store, "blocks", id))
		if err == nil {
			b, err := readLimit(f, limit)
			f.Close()
			if err == nil && blockID(b) == id {
				return b, nil
			}
		}
	}
	return nil, os.ErrNotExist
}
