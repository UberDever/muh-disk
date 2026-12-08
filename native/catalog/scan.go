package catalog

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/sync/errgroup"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
)

const scanConcurrency = 4

type Rules struct {
	MIME        string
	MinBytes    int64
	OriginalTTL time.Duration
	Reclassify  bool `json:",omitempty"` // Apply an explicit routing change on the next reviewed commit.
}

func DefaultRules() Rules {
	return Rules{MIME: "image/*,video/*,audio/*,application/octet-stream", MinBytes: 8 << 20}
}

type inventory struct {
	registry map[string][]byte
	clean    map[string]bool
	small    map[string]bool
	blobs    map[string]Blob
	deleted  map[string]bool
	local    map[string]bool
	expired  map[string]bool
}

func collect(root string) (inventory, error) {
	return collectContext(context.Background(), root, fileID{})
}

func collectContext(ctx context.Context, root string, clock fileID) (inventory, error) {
	tracked, err := gitstore.Tracked(root)
	if err != nil {
		return inventory{}, err
	}
	return collectPaths(ctx, root, clock, tracked)
}

func collectPaths(ctx context.Context, root string, clock fileID, tracked []string) (inventory, error) {
	s := inventory{registry: map[string][]byte{}, small: map[string]bool{}, blobs: map[string]Blob{}, deleted: map[string]bool{}, local: map[string]bool{}, expired: map[string]bool{}}
	var err error
	for _, p := range tracked {
		if strings.HasPrefix(p, ".muh-disk/") {
			continue
		}
		if !safePath(p) {
			return s, fmt.Errorf("unsafe tracked path %q", p)
		}
		s.small[p] = true
	}
	for _, dir := range []string{pointers, tombstones} {
		err := eachRecord(root, dir, func(name string, raw []byte) error {
			s.registry[path.Join(dir, name)] = raw
			if dir == pointers {
				b, err := pointerRecord(name, raw)
				if err != nil {
					return err
				}
				s.blobs[b.Path] = b
			} else {
				p, err := logicalRecord(dir, name, raw)
				if err != nil {
					return err
				}
				s.deleted[p] = true
			}
			return nil
		})
		if err != nil {
			return s, err
		}
	}
	// Older releases changed working records before writing the index. Keep an
	// indexed deletion visible for an explicit restore, and a still-indexed
	// pointer visible for an explicit delete. A plain commit cannot infer a
	// user's approval from an externally edited registry.
	var splits []string
	for _, p := range tracked {
		dir := path.Dir(p)
		if s.registry[p] == nil && (dir == tombstones || (dir == pointers && s.registry[path.Join(tombstones, path.Base(p))] != nil)) {
			splits = append(splits, p)
		}
	}
	if len(splits) > 0 {
		entries, err := gitstore.IndexRecords(root, splits)
		if err != nil {
			return s, err
		}
		for p, raw := range entries {
			if path.Dir(p) == tombstones {
				logical, err := logicalRecord(tombstones, path.Base(p), raw)
				if err != nil {
					return s, err
				}
				s.deleted[logical] = true
			} else {
				b, err := pointerRecord(path.Base(p), raw)
				if err != nil {
					return s, err
				}
				s.blobs[b.Path] = b
			}
		}
	}
	err = gitstore.WithIgnoreCheck(root, func(isIgnored func(string) (bool, error)) error {
		return walkWorktree(ctx, root, clock, func(rel string, typ os.FileMode) error {
			if !s.small[rel] && s.blobs[rel].Path == "" && !s.deleted[rel] {
				ignore, err := isIgnored(rel)
				if err != nil {
					return err
				}
				if ignore {
					return nil
				}
			}
			if !typ.IsRegular() {
				return fmt.Errorf("move or ignore unsupported entry %q before committing", rel)
			}
			s.local[rel] = true
			return nil
		})
	})
	if err != nil {
		return s, err
	}
	// Expiry records only affect paths that are absent from this worktree.
	// Check both ordinary tracked paths and external blob pointers.
	needsExpiry := false
	for p := range s.blobs {
		if !s.local[p] {
			needsExpiry = true
			break
		}
	}
	if !needsExpiry {
		for p := range s.small {
			if !s.local[p] {
				needsExpiry = true
				break
			}
		}
	}
	if !needsExpiry {
		return s, nil
	}
	states, err := allOrigins(root)
	if err != nil {
		return s, err
	}
	for _, state := range states {
		if !state.Pulled && (!state.ExpiredAt.IsZero() || !state.Moving.IsZero()) {
			prior, e := readRecord(root, path.Join(baselines, key(state.Path)))
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				return s, e
			}
			if string(prior) == state.CID {
				s.expired[state.Path] = true
			}
		}
	}
	return s, err
}

func (s inventory) missing(p string) bool {
	return !s.local[p] && !s.expired[p] && (s.small[p] || s.blobs[p].Path != "")
}

func Decisions(root string) (missing, reappeared []string, err error) {
	s, err := collect(root)
	if err != nil {
		return nil, nil, err
	}
	for p := range s.small {
		if s.missing(p) {
			missing = append(missing, p)
		}
	}
	for p := range s.blobs {
		if s.missing(p) && !s.small[p] {
			missing = append(missing, p)
		}
	}
	for p := range s.deleted {
		if s.local[p] {
			reappeared = append(reappeared, p)
		}
	}
	slices.Sort(missing)
	slices.Sort(reappeared)
	return missing, reappeared, nil
}

func Review(root string) ([]string, error) {
	missing, _, err := Decisions(root)
	return missing, err
}

func (r Rules) external(p string, f *os.File, size int64) (bool, error) {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown":
		return matchesMIME(r.MIME, "text/markdown"), nil
	}
	if r.MIME == "*/*" || r.MinBytes > 0 && size >= r.MinBytes {
		return true, nil
	}
	typ := mime.TypeByExtension(path.Ext(p))
	if typ == "" {
		var header [512]byte
		n, err := f.ReadAt(header[:], 0)
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		typ = http.DetectContentType(header[:n])
	}
	typ, _, _ = strings.Cut(typ, ";")
	return matchesMIME(r.MIME, typ), nil
}

func Scan(ctx context.Context, root string, n *content.Node, confirmedDeletes []string) ([]string, error) {
	return ScanWithRules(ctx, root, n, confirmedDeletes, DefaultRules())
}

func ScanWithRules(ctx context.Context, root string, n *content.Node, confirmedDeletes []string, rules Rules) ([]string, error) {
	return ScanDecisions(ctx, root, n, confirmedDeletes, nil, rules)
}

type changeSet struct {
	write   map[string][]byte
	remove  []string
	stage   []string
	untrack []string
	seen    []Blob
	origins []originState
}

type blobChange int

const (
	localVersion blobChange = iota
	peerVersion
	bothChanged
)

// Compare the local bytes with the current pointer and the last materialized
// version before either updating that pointer or converting the file to Git.
func compareBlob(root string, pointer Blob, localCID string) (blobChange, error) {
	if localCID == pointer.CID {
		return localVersion, nil
	}
	prior, err := readRecord(root, path.Join(baselines, key(pointer.Path)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return localVersion, err
	}
	switch string(prior) {
	case localCID:
		return peerVersion, nil
	case pointer.CID:
		return localVersion, nil
	default:
		return bothChanged, nil
	}
}

func (cs *changeSet) record(ctx context.Context, root, p string, s inventory, n *content.Node, rules Rules, cache *hashCache) error {
	d, err := openDir(root, path.Dir(p), false)
	if err != nil {
		return err
	}
	defer d.Close()
	prev, wasBlob := s.blobs[p]
	ptr := path.Join(pointers, key(p))
	if wasBlob && !rules.Reclassify && !s.small[p] {
		id, err := statRegularAt(d, path.Base(p))
		if err != nil {
			return err
		}
		if hit, ok := cache.get(p, id); ok && hit.Applied && hit.CID == prev.CID && id.Size == prev.Size {
			matches, err := baselineMatches(root, prev)
			if err != nil {
				return err
			}
			if matches {
				if !s.clean[ptr] {
					cs.stage = append(cs.stage, ptr)
				}
				return nil
			}
		}
	}
	f, err := openRegular(d, path.Base(p))
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	isBlob := wasBlob
	if rules.Reclassify || (!wasBlob && !s.small[p]) {
		isBlob, err = rules.external(p, f, st.Size())
		if err != nil {
			return err
		}
	}
	if !isBlob && !wasBlob {
		cs.stage = append(cs.stage, p)
		return nil
	}
	id, err := identify(f)
	if err != nil {
		return err
	}
	cid, err := cache.hash(ctx, p, f, id)
	if err != nil {
		return err
	}
	after, err := identify(f)
	if err != nil {
		return err
	}
	if after != id || id.Size != st.Size() {
		return fmt.Errorf("file %q changed during scan; retry", p)
	}
	b := Blob{Path: p, CID: cid, Size: st.Size()}
	if wasBlob {
		change, err := compareBlob(root, prev, cid)
		if err != nil {
			return err
		}
		switch change {
		case peerVersion:
			return nil
		case bothChanged:
			return fmt.Errorf("local and catalog versions differ for %q; move your copy aside and pull the catalog version before reconciling changes", p)
		}
	}
	if !isBlob {
		cs.stage = append(cs.stage, p)
		cs.remove = append(cs.remove, ptr)
		return nil
	}
	state, err := prepareOrigin(ctx, root, n, f, b, id, !wasBlob || prev != b || s.deleted[p])
	if err != nil {
		return err
	}
	if state != nil {
		cs.origins = append(cs.origins, *state)
	}
	if !wasBlob || prev != b {
		raw, err := encode('b', p, cid, strconv.FormatInt(st.Size(), 10))
		if err != nil {
			return err
		}
		cs.write[ptr] = raw
	}
	if !wasBlob || prev != b || !s.clean[ptr] {
		cs.stage = append(cs.stage, ptr)
	}
	cs.seen = append(cs.seen, b)
	if s.small[p] {
		cs.untrack = append(cs.untrack, p)
	}
	return nil
}

func ScanDecisions(ctx context.Context, root string, n *content.Node, deletes, restores []string, rules Rules) ([]string, error) {
	return scanDecisions(ctx, root, n, deletes, restores, rules, false, nil, nil)
}

// StageReviewed saves the reviewed files and representation changes in one Git index write.
func StageReviewed(ctx context.Context, root string, n *content.Node, deletes, restores []string, rules Rules, progress func(int, int, string), phase func(string)) error {
	_, err := scanDecisions(ctx, root, n, deletes, restores, rules, true, progress, phase)
	return err
}

func scanDecisions(ctx context.Context, root string, n *content.Node, deletes, restores []string, rules Rules, stageAll bool, progress func(int, int, string), phase func(string)) ([]string, error) {
	if rules.MinBytes < 0 {
		return nil, errors.New("minimum blob size must be nonnegative")
	}
	if err := RecoverReviewed(root); err != nil {
		return nil, err
	}
	if err := checkPendingStages(root); err != nil {
		return nil, err
	}
	cache := loadHashCache(root)
	index, err := gitstore.ReadReviewIndex(root)
	if err != nil {
		return nil, err
	}
	s, err := collectPaths(ctx, root, cache.clock, index.Paths())
	if err != nil {
		return nil, err
	}
	s.clean, err = gitstore.CleanIndexPaths(root, cache.clock.Dev, cache.clock.Ctime)
	if err != nil {
		return nil, err
	}
	cs := changeSet{write: map[string][]byte{}}
	restore := map[string]bool{}
	alreadyStaged := map[string]bool{}
	decisionSources := make(map[string]*fileID)
	retries, err := readStagedDecisions(root, s, deletes, restores)
	if err != nil {
		return nil, err
	}
	for _, p := range restores {
		if !s.deleted[p] || !s.local[p] {
			done, err := retries.contains(p, s, false)
			if err != nil {
				return nil, err
			}
			if done {
				alreadyStaged[p] = true
				continue
			}
			return nil, fmt.Errorf("%q is no longer a restore candidate", p)
		}
		if !restore[p] {
			id, err := sourceStat(root, p)
			if err != nil {
				return nil, err
			}
			decisionSources[p] = &id
			cs.remove = append(cs.remove, path.Join(tombstones, key(p)))
		}
		restore[p] = true
	}
	for _, p := range deletes {
		if !s.missing(p) {
			done, err := retries.contains(p, s, true)
			if err != nil {
				return nil, err
			}
			if done {
				continue
			}
			return nil, fmt.Errorf("%q is no longer missing", p)
		}
		marker := path.Join(tombstones, key(p))
		if _, ok := cs.write[marker]; ok {
			continue
		}
		raw, err := encode('d', p)
		if err != nil {
			return nil, err
		}
		decisionSources[p] = nil
		cs.write[marker] = raw
		cs.stage = append(cs.stage, marker)
		if s.blobs[p].Path != "" {
			cs.remove = append(cs.remove, path.Join(pointers, key(p)))
		}
		if s.small[p] {
			if stageAll {
				cs.untrack = append(cs.untrack, p)
			} else {
				cs.stage = append(cs.stage, p)
			}
		}
	}
	// Files can be read independently. Keep the Git index and catalog
	// publication below this barrier so a scan error cannot commit a partial list.
	group, scanCtx := errgroup.WithContext(ctx)
	group.SetLimit(scanConcurrency)
	var mu sync.Mutex
	candidates := make([]string, 0)
	for p := range s.local {
		if alreadyStaged[p] || (s.deleted[p] && !restore[p]) {
			continue
		}
		if !rules.Reclassify && !restore[p] && s.small[p] && s.clean[p] && s.blobs[p].Path == "" {
			continue
		}
		candidates = append(candidates, p)
	}
	for i, p := range candidates {
		if scanCtx.Err() != nil {
			break
		}
		if progress != nil {
			progress(i+1, len(candidates), p)
		}
		group.Go(func() error {
			part := changeSet{write: map[string][]byte{}}
			if err := part.record(scanCtx, root, p, s, n, rules, cache); err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			for name, raw := range part.write {
				cs.write[name] = raw
			}
			cs.remove = append(cs.remove, part.remove...)
			cs.stage = append(cs.stage, part.stage...)
			cs.untrack = append(cs.untrack, part.untrack...)
			cs.seen = append(cs.seen, part.seen...)
			cs.origins = append(cs.origins, part.origins...)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if phase != nil {
		phase(fmt.Sprintf("Hashed %d blob payloads · saving file metadata and Git index", cache.hashes.Load()))
	}
	cs.stage = append(cs.stage, cs.remove...)
	slices.Sort(cs.stage)
	stage := (stageAll || len(cs.untrack) > 0 || len(cs.origins) > 0) && (len(cs.stage) > 0 || len(cs.untrack) > 0)
	checkSources := func() error {
		for p, want := range decisionSources {
			current, err := sourceStat(root, p)
			if errors.Is(err, os.ErrNotExist) {
				if want == nil {
					continue
				}
			} else if err != nil {
				return err
			} else if want != nil && *want == current {
				continue
			}
			return fmt.Errorf("file %q changed since the decision; review and retry", p)
		}
		return nil
	}
	var checkIndex func() error
	if stage {
		touched := index.PathSet()
		for _, group := range [][]string{cs.stage, cs.untrack, deletes, restores} {
			for _, p := range group {
				if safePath(p) {
					touched.Add(p)
					continue
				}
				raw := cs.write[p]
				if raw == nil {
					raw = s.registry[p]
				}
				if raw == nil {
					continue
				}
				logical, err := logicalRecord(path.Dir(p), path.Base(p), raw)
				if err != nil {
					return nil, err
				}
				touched.Add(logical)
			}
		}
		checkIndex = func() error {
			if err := checkSources(); err != nil {
				return err
			}
			return index.CheckChanges(root, func(p string, raw []byte) error {
				if raw != nil {
					var err error
					p, err = logicalRecord(path.Dir(p), path.Base(p), raw)
					if err != nil {
						return err
					}
				}
				if touched.Overlaps(p) {
					return fmt.Errorf("Git index changed at %q during review; review and retry", p)
				}
				return nil
			})
		}
	}
	if stage && (len(cs.write) > 0 || len(cs.remove) > 0) {
		if err := cs.stageRegistry(root, s, checkIndex); err != nil {
			return nil, err
		}
	} else {
		if !stage {
			if err := checkSources(); err != nil {
				return nil, err
			}
		}
		for p, raw := range cs.write {
			if err := putRecord(root, p, raw); err != nil {
				return nil, err
			}
		}
		for _, p := range cs.remove {
			if err := removeRecord(root, p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		if stage {
			if err := gitstore.StageRecords(root, cs.stage, cs.untrack, nil, func(publish func() error) error {
				if err := checkIndex(); err != nil {
					return err
				}
				return publish()
			}); err != nil {
				return nil, err
			}
		}
		for _, b := range cs.seen {
			if err := remember(root, b); err != nil {
				return nil, err
			}
		}
		for _, state := range cs.origins {
			if err := saveNewOrigin(root, state); err != nil {
				return nil, err
			}
		}
	}
	for _, b := range cs.seen {
		entry, ok := cache.entries[b.Path]
		if ok && entry.CID == b.CID && !entry.Applied {
			entry.Applied = true
			cache.entries[b.Path] = entry
			cache.dirty = true
		}
	}
	cache.save(root, s.local)
	return cs.stage, nil
}
