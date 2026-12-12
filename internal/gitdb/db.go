// Package gitdb stores the registry in a bare libgit2 repository.
// Callers serialize operations on each repository.
package gitdb

/*
#cgo pkg-config: libgit2
#include "db.h"
*/
import "C"
import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unsafe"
)

type DB string

const Checkpoint = "refs/muh-disk/complete"

var ErrConflict = errors.New("Git merge conflict")

func init() { C.git_libgit2_init() }
func str(s string) (*C.char, func()) {
	p := C.CString(s)
	return p, func() { C.free(unsafe.Pointer(p)) }
}
func check(rc C.int) error {
	if rc >= 0 {
		return nil
	}
	e := C.git_error_last()
	if e == nil {
		return fmt.Errorf("libgit2 error %d", rc)
	}
	return errors.New(C.GoString(e.message))
}
func (d DB) with(create bool, fn func(*C.git_repository) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p, done := str(string(d))
	defer done()
	var r *C.git_repository
	var rc C.int
	if create {
		rc = C.git_repository_init(&r, p, 1)
	} else {
		rc = C.git_repository_open_bare(&r, p)
	}
	if err := check(rc); err != nil {
		return err
	}
	defer C.git_repository_free(r)
	return fn(r)
}
func (d DB) Init() error       { return d.with(true, func(*C.git_repository) error { return nil }) }
func oid(id *C.git_oid) string { return hex.EncodeToString(C.GoBytes(unsafe.Pointer(id), 20)) }
func lookup(r *C.git_repository, ref string) (*C.git_commit, error) {
	p, f := str(ref)
	defer f()
	var obj *C.git_object
	rc := C.git_revparse_single(&obj, r, p)
	if rc == C.GIT_ENOTFOUND || rc == C.GIT_EUNBORNBRANCH {
		return nil, nil
	}
	if err := check(rc); err != nil {
		return nil, err
	}
	if C.git_object_type(obj) != C.GIT_OBJECT_COMMIT {
		C.git_object_free(obj)
		return nil, errors.New("expected commit")
	}
	return (*C.git_commit)(unsafe.Pointer(obj)), nil
}
func (d DB) Ref(ref string) (id string, err error) {
	err = d.with(false, func(r *C.git_repository) error {
		c, e := lookup(r, ref)
		if c != nil {
			defer C.git_commit_free(c)
			id = oid(C.git_commit_id(c))
		}
		return e
	})
	return
}
func update(r *C.git_repository, ref string, c *C.git_commit) error {
	p, f := str(ref)
	defer f()
	var out *C.git_reference
	defer func() { C.git_reference_free(out) }()
	if ref == "HEAD" {
		var sym *C.git_reference
		h := C.git_reference_lookup(&sym, r, p)
		if err := check(h); err != nil {
			return err
		}
		defer C.git_reference_free(sym)
		p = C.git_reference_symbolic_target(sym)
		if p == nil {
			return errors.New("detached HEAD")
		}
	}
	return check(C.git_reference_create(&out, r, p, C.git_commit_id(c), 1, nil))
}
func (d DB) SetRef(ref, id string) error {
	return d.with(false, func(r *C.git_repository) error {
		c, e := lookup(r, id)
		if e != nil {
			return e
		}
		if c == nil {
			return errors.New("unknown commit")
		}
		defer C.git_commit_free(c)
		return update(r, ref, c)
	})
}
func (d DB) ClearCheckpoint() error {
	return d.with(false, func(r *C.git_repository) error {
		p, done := str(Checkpoint)
		defer done()
		rc := C.git_reference_remove(r, p)
		if rc == C.GIT_ENOTFOUND {
			return nil
		}
		return check(rc)
	})
}
func makeCommit(r *C.git_repository, idx *C.git_index, name, msg string, a, b *C.git_commit) error {
	n, f := str(name)
	defer f()
	m, f := str(msg)
	defer f()
	var id C.git_oid
	return check(C.md_commit(&id, r, idx, n, m, a, b))
}
func (d DB) Commit(changes map[string]*[]byte, name string) error {
	return d.CommitFrom("HEAD", changes, name, "Commit selected files")
}

// CommitFrom publishes only if parent is still the tip. libgit2 checks the
// first parent when it updates HEAD, including against external Git writers.
func (d DB) CommitFrom(parent string, changes map[string]*[]byte, name, message string) error {
	return d.commitFrom(parent, changes, name, message, nil)
}

// CommitProgress reports successful object writes. Deletions update the
// index only. The last callback runs just before creating the tree and commit.
func (d DB) CommitProgress(changes map[string]*[]byte, name string, progress func(done, total int)) error {
	return d.commitFrom("HEAD", changes, name, "Commit selected files", progress)
}

func (d DB) commitFrom(parent string, changes map[string]*[]byte, name, message string, progress func(done, total int)) error {
	return d.with(false, func(r *C.git_repository) error {
		head, e := lookup(r, parent)
		if e != nil {
			return e
		}
		if head == nil && parent != "HEAD" {
			return errors.New("missing parent commit")
		}
		defer C.git_commit_free(head)
		var idx *C.git_index
		defer func() { C.git_index_free(idx) }()
		if e = check(C.md_index(&idx, r, head)); e != nil {
			return e
		}
		// Remove old paths first when a file replaces a directory or vice versa.
		total, done := 0, 0
		for path, data := range changes {
			if data != nil {
				total++
				continue
			}
			p, free := str(path)
			rc := C.git_index_remove_bypath(idx, p)
			free()
			if e = check(rc); e != nil {
				return e
			}
		}
		if progress != nil {
			progress(0, total)
		}
		for path, data := range changes {
			if data == nil {
				continue
			}
			p, free := str(path)
			rc := C.md_put(idx, r, p, unsafe.Pointer(unsafe.SliceData(*data)), C.size_t(len(*data)))
			free()
			if e = check(rc); e != nil {
				return e
			}
			done++
			if progress != nil {
				progress(done, total)
			}
		}
		return makeCommit(r, idx, name, message, head, nil)
	})
}

// ChangedFiles compares tree entries without loading file contents.
func (d DB) ChangedFiles(old, head string) (count int, sample []string, err error) {
	err = d.with(false, func(r *C.git_repository) error {
		var trees [2]*C.git_tree
		for i, ref := range []string{old, head} {
			if ref == "" {
				continue
			}
			c, err := lookup(r, ref)
			if err != nil {
				return err
			}
			if c == nil {
				return errors.New("missing checkout commit")
			}
			defer C.git_commit_free(c)
			if err = check(C.git_commit_tree(&trees[i], c)); err != nil {
				return err
			}
			defer C.git_tree_free(trees[i])
		}
		var diff *C.git_diff
		if err := check(C.git_diff_tree_to_tree(&diff, r, trees[0], trees[1], nil)); err != nil {
			return err
		}
		defer C.git_diff_free(diff)
		count = int(C.git_diff_num_deltas(diff))
		for i := 0; i < min(count, 2); i++ {
			delta := C.git_diff_get_delta(diff, C.size_t(i))
			sample = append(sample, C.GoString(delta.new_file.path))
		}
		return nil
	})
	return
}

func (d DB) Entries(ref string) (map[string][]byte, error) {
	return d.EntriesProgress(ref, nil)
}

func (d DB) EntriesProgress(ref string, progress func(done, total int)) (files map[string][]byte, err error) {
	files = map[string][]byte{}
	err = d.Walk(ref, progress, func(p string, _ ObjectID, read func() ([]byte, error)) error {
		data, e := read()
		if e == nil {
			files[p] = data
		}
		return e
	})
	return
}

type ObjectID [20]byte

// Walk reads the index once. read is valid only during the callback.
// Structural checks need only names. Full audits can discard each body in turn.
func (d DB) Walk(ref string, progress func(int, int), visit func(string, ObjectID, func() ([]byte, error)) error) error {
	return d.with(false, func(r *C.git_repository) error {
		head, e := lookup(r, ref)
		if e != nil || head == nil {
			return e
		}
		defer C.git_commit_free(head)
		var idx *C.git_index
		defer func() { C.git_index_free(idx) }()
		if e = check(C.md_index(&idx, r, head)); e != nil {
			return e
		}
		total := C.git_index_entrycount(idx)
		for i := C.size_t(0); i < total; i++ {
			entry := C.git_index_get_byindex(idx, i)
			if entry.mode != C.GIT_FILEMODE_BLOB {
				return errors.New("unsupported Git entry")
			}
			id := *(*ObjectID)(unsafe.Pointer(&entry.id))
			if err := visit(C.GoString(entry.path), id, func() ([]byte, error) { return readEntry(r, &entry.id) }); err != nil {
				return err
			}
			if progress != nil {
				progress(int(i)+1, int(total))
			}
		}
		return nil
	})
}

func readEntry(r *C.git_repository, id *C.git_oid) ([]byte, error) {
	var b *C.git_blob
	if err := check(C.git_blob_lookup(&b, r, id)); err != nil {
		return nil, err
	}
	defer C.git_blob_free(b)
	size := C.git_blob_rawsize(b)
	if size > 8<<20 {
		return nil, errors.New("inline entry exceeds 8 MiB")
	}
	return C.GoBytes(C.git_blob_rawcontent(b), C.int(size)), nil
}

// Directory reads one tree directly. Building a Git index would expand
// every subtree, even when Browse only needs the names of those folders.
func (d DB) Directory(ctx context.Context, ref, dir string) (files map[string][]byte, folders []string, err error) {
	return d.directory(ctx, ref, dir, true)
}
func (d DB) DirectoryNames(ctx context.Context, ref, dir string) (map[string][]byte, []string, error) {
	return d.directory(ctx, ref, dir, false)
}
func (d DB) directory(ctx context.Context, ref, dir string, bodies bool) (files map[string][]byte, folders []string, err error) {
	files = map[string][]byte{}
	err = d.with(false, func(r *C.git_repository) error {
		head, e := lookup(r, ref)
		if e != nil || head == nil {
			return e
		}
		defer C.git_commit_free(head)
		var tree *C.git_tree
		if e = check(C.git_commit_tree(&tree, head)); e != nil {
			return e
		}
		defer C.git_tree_free(tree)
		prefix := ""
		if dir != "" {
			p, free := str(dir)
			defer free()
			var entry *C.git_tree_entry
			rc := C.git_tree_entry_bypath(&entry, tree, p)
			if rc == C.GIT_ENOTFOUND {
				return nil
			} // Local folder absent from HEAD.
			if e = check(rc); e != nil {
				return e
			}
			defer C.git_tree_entry_free(entry)
			if C.git_tree_entry_filemode(entry) != C.GIT_FILEMODE_TREE {
				return nil
			}
			var sub *C.git_tree
			if e = check(C.git_tree_lookup(&sub, r, C.git_tree_entry_id(entry))); e != nil {
				return e
			}
			defer C.git_tree_free(sub)
			tree = sub
			prefix = dir + "/"
		}
		total := C.git_tree_entrycount(tree)
		for i := C.size_t(0); i < total; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			entry := C.git_tree_entry_byindex(tree, i)
			name := prefix + C.GoString(C.git_tree_entry_name(entry))
			switch C.git_tree_entry_filemode(entry) {
			case C.GIT_FILEMODE_TREE:
				folders = append(folders, name)
			case C.GIT_FILEMODE_BLOB:
				if !bodies {
					files[name] = nil
					continue
				}
				data, err := readEntry(r, C.git_tree_entry_id(entry))
				if err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
				files[name] = data
			default:
				return errors.New("unsupported Git entry")
			}
		}
		return nil
	})
	return
}

// SelectedEntries reads exactly the paths needed to validate a selection.
// Absence from the tree is normal for new files.
func (d DB) SelectedEntries(paths []string) (map[string][]byte, error) {
	return d.SelectedAt("HEAD", paths)
}
func (d DB) SelectedAt(ref string, paths []string) (map[string][]byte, error) {
	files := make(map[string][]byte, len(paths))
	err := d.with(false, func(r *C.git_repository) error {
		head, e := lookup(r, ref)
		if e != nil || head == nil {
			return e
		}
		defer C.git_commit_free(head)
		var tree *C.git_tree
		if e = check(C.git_commit_tree(&tree, head)); e != nil {
			return e
		}
		defer C.git_tree_free(tree)
		for _, name := range paths {
			p, free := str(name)
			var entry *C.git_tree_entry
			rc := C.git_tree_entry_bypath(&entry, tree, p)
			free()
			if rc == C.GIT_ENOTFOUND {
				continue
			}
			if err := check(rc); err != nil {
				return err
			}
			mode := C.git_tree_entry_filemode(entry)
			if mode == C.GIT_FILEMODE_TREE {
				C.git_tree_entry_free(entry)
				continue
			}
			if mode != C.GIT_FILEMODE_BLOB {
				C.git_tree_entry_free(entry)
				return errors.New("unsupported Git entry")
			}
			data, err := readEntry(r, C.git_tree_entry_id(entry))
			C.git_tree_entry_free(entry)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			files[name] = data
		}
		return nil
	})
	return files, err
}

// PreviousEntries returns the last recorded value of each currently absent
// path on HEAD's first-parent history. The caller uses this once when upgrading
// local checkout metadata. Read only the requested paths and bounded blobs.
func (d DB) PreviousEntries(paths []string, limit int64) (map[string][]byte, error) {
	found := make(map[string][]byte)
	err := d.with(false, func(r *C.git_repository) error {
		pending := make(map[string]*C.char, len(paths))
		for _, name := range paths {
			p, done := str(name)
			defer done()
			pending[name] = p
		}
		c, err := lookup(r, "HEAD")
		if err != nil {
			return err
		}
		defer func() { C.git_commit_free(c) }()
		for len(pending) > 0 && c != nil && C.git_commit_parentcount(c) > 0 {
			var parent *C.git_commit
			if err := check(C.git_commit_parent(&parent, c, 0)); err != nil {
				return err
			}
			C.git_commit_free(c)
			c = parent
			var tree *C.git_tree
			if err := check(C.git_commit_tree(&tree, c)); err != nil {
				return err
			}
			err := previousEntriesInTree(r, tree, pending, limit, found)
			C.git_tree_free(tree)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return found, err
}

func previousEntriesInTree(r *C.git_repository, tree *C.git_tree, pending map[string]*C.char, limit int64, found map[string][]byte) error {
	for name, path := range pending {
		var entry *C.git_tree_entry
		rc := C.git_tree_entry_bypath(&entry, tree, path)
		if rc == C.GIT_ENOTFOUND {
			continue
		}
		if err := check(rc); err != nil {
			return err
		}
		delete(pending, name)
		if C.git_tree_entry_filemode(entry) != C.GIT_FILEMODE_BLOB {
			C.git_tree_entry_free(entry)
			continue
		}
		var blob *C.git_blob
		rc = C.git_blob_lookup(&blob, r, C.git_tree_entry_id(entry))
		C.git_tree_entry_free(entry)
		if err := check(rc); err != nil {
			return err
		}
		if size := C.git_blob_rawsize(blob); uint64(size) <= uint64(limit) {
			found[name] = C.GoBytes(C.git_blob_rawcontent(blob), C.int(size))
		}
		C.git_blob_free(blob)
	}
	return nil
}
func (d DB) Pack() (string, []byte, error) { return d.PackSince("HEAD", nil) }

// RecentBases offers a bounded first-parent history when two peers have
// diverged. Always send full object IDs, never peer-supplied revspecs.
func (d DB) RecentBases(tip string) (ids []string, err error) {
	if !commitID(tip) {
		return nil, nil
	}
	err = d.with(false, func(r *C.git_repository) error {
		c, e := lookup(r, tip)
		if e != nil || c == nil {
			return e
		}
		defer func() { C.git_commit_free(c) }()
		for len(ids) < 8 && C.git_commit_parentcount(c) > 0 {
			var parent *C.git_commit
			if e = check(C.git_commit_parent(&parent, c, 0)); e != nil {
				return e
			}
			C.git_commit_free(c)
			c = parent
			ids = append(ids, oid(C.git_commit_id(c)))
		}
		return nil
	})
	return
}

func commitID(s string) bool { return len(s) == 40 && strings.Trim(s, "0123456789abcdef") == "" }

// PackSince excludes objects reachable from a commit the receiver has.
// A nil pack for a nonempty tip means the receiver already has that history.
func (d DB) PackSince(ref string, have []string) (id string, pack []byte, err error) {
	err = d.with(false, func(r *C.git_repository) error {
		c, e := lookup(r, ref)
		if e != nil || c == nil {
			return e
		}
		defer C.git_commit_free(c)
		id = oid(C.git_commit_id(c))
		var base *C.git_commit
		for _, candidate := range have[:min(len(have), 9)] {
			if !commitID(candidate) {
				continue
			}
			base, e = lookup(r, candidate)
			if e != nil {
				return e
			}
			if base != nil {
				defer C.git_commit_free(base)
				if candidate == id {
					return nil
				}
				ahead := C.git_graph_descendant_of(r, C.git_commit_id(base), C.git_commit_id(c))
				if e = check(ahead); e != nil {
					return e
				}
				if ahead == 1 {
					return nil
				}
				break
			}
		}
		var buf C.git_buf
		defer C.git_buf_dispose(&buf)
		if e = check(C.md_pack(&buf, r, c, base)); e != nil {
			return e
		}
		if buf.size > 128<<20 {
			return errors.New("metadata pack exceeds 128 MiB")
		}
		pack = C.GoBytes(unsafe.Pointer(buf.ptr), C.int(buf.size))
		return nil
	})
	return
}
func (d DB) Import(id string, pack []byte) error {
	if !commitID(id) {
		return errors.New("invalid peer commit ID")
	}
	return d.with(false, func(r *C.git_repository) error {
		if len(pack) > 0 {
			if e := check(C.md_unpack(r, unsafe.Pointer(unsafe.SliceData(pack)), C.size_t(len(pack)))); e != nil {
				return e
			}
		}
		c, e := lookup(r, id)
		if e != nil {
			return e
		}
		if c == nil {
			return errors.New("pack lacks advertised commit")
		}
		C.git_commit_free(c)
		return nil
	})
}

type ConflictPaths struct{ Paths []string }

func (c *ConflictPaths) Error() string { return "Git conflict: " + strings.Join(c.Paths, ", ") }
func (c *ConflictPaths) Unwrap() error { return ErrConflict }
func conflictPaths(idx *C.git_index) (*ConflictPaths, error) {
	var it *C.git_index_conflict_iterator
	if e := check(C.git_index_conflict_iterator_new(&it, idx)); e != nil {
		return nil, e
	}
	defer C.git_index_conflict_iterator_free(it)
	list := new(ConflictPaths)
	for {
		var base, ours, theirs *C.git_index_entry
		rc := C.git_index_conflict_next(&base, &ours, &theirs, it)
		if rc == C.GIT_ITEROVER {
			break
		}
		if e := check(rc); e != nil {
			return nil, e
		}
		entry := ours
		if entry == nil {
			entry = theirs
		}
		if entry == nil {
			entry = base
		}
		list.Paths = append(list.Paths, C.GoString(entry.path))
	}
	return list, nil
}
func (d DB) Merge(id, name string, side int, ffOnly bool) error {
	return d.MergeEdited(id, name, side, ffOnly, nil)
}
func (d DB) MergeEdited(id, name string, side int, ffOnly bool, edits map[string][]byte) error {
	return d.with(false, func(r *C.git_repository) error {
		other, e := lookup(r, id)
		if e != nil {
			return e
		}
		if other == nil {
			return errors.New("unknown peer tip")
		}
		defer C.git_commit_free(other)
		head, e := lookup(r, "HEAD")
		if e != nil {
			return e
		}
		defer C.git_commit_free(head)
		if head == nil {
			return update(r, "HEAD", other)
		}
		a, b := C.git_commit_id(head), C.git_commit_id(other)
		if oid(a) == oid(b) {
			return nil
		}
		ff := C.git_graph_descendant_of(r, b, a)
		if e = check(ff); e != nil {
			return e
		}
		if ff == 1 {
			return update(r, "HEAD", other)
		}
		if ffOnly {
			return errors.New("peer changed during sync; integrate its new HEAD")
		}
		ahead := C.git_graph_descendant_of(r, a, b)
		if e = check(ahead); e != nil {
			return e
		}
		if ahead == 1 {
			return nil
		}
		var idx *C.git_index
		if e = check(C.git_merge_commits(&idx, r, head, other, nil)); e != nil {
			return e
		}
		defer C.git_index_free(idx)
		if C.git_index_has_conflicts(idx) != 0 {
			if side == 0 {
				paths, err := conflictPaths(idx)
				if err != nil {
					return err
				}
				return paths
			}
			if e = check(C.md_conflicts(idx, C.int(side))); e != nil {
				return e
			}
		}
		for path, data := range edits {
			p, free := str(path)
			rc := C.md_put(idx, r, p, unsafe.Pointer(unsafe.SliceData(data)), C.size_t(len(data)))
			free()
			if e := check(rc); e != nil {
				return e
			}
		}
		return makeCommit(r, idx, name, "Merge peer changes", head, other)
	})
}

// Changed reads the target contents only for paths that differ from the checkpoint.
func (d DB) Changed(old, target string) (map[string][]byte, error) {
	if old == "" {
		return d.Entries(target)
	}
	out := map[string][]byte{}
	err := d.with(false, func(r *C.git_repository) error {
		trees := [2]*C.git_tree{}
		defer func() {
			for _, t := range trees {
				C.git_tree_free(t)
			}
		}()
		for i, ref := range []string{old, target} {
			c, e := lookup(r, ref)
			if e != nil {
				return e
			}
			if c == nil {
				return errors.New("missing comparison commit")
			}
			rc := C.git_commit_tree(&trees[i], c)
			C.git_commit_free(c)
			if e = check(rc); e != nil {
				return e
			}
		}
		var diff *C.git_diff
		if e := check(C.git_diff_tree_to_tree(&diff, r, trees[0], trees[1], nil)); e != nil {
			return e
		}
		defer C.git_diff_free(diff)
		for i := C.size_t(0); i < C.git_diff_num_deltas(diff); i++ {
			delta := C.git_diff_get_delta(diff, i)
			if delta.status == C.GIT_DELTA_DELETED {
				continue
			}
			var b *C.git_blob
			if e := check(C.git_blob_lookup(&b, r, &delta.new_file.id)); e != nil {
				return e
			}
			size := C.git_blob_rawsize(b)
			if size > 8<<20 {
				C.git_blob_free(b)
				return errors.New("oversize metadata")
			}
			out[C.GoString(delta.new_file.path)] = C.GoBytes(C.git_blob_rawcontent(b), C.int(size))
			C.git_blob_free(b)
		}
		return nil
	})
	return out, err
}
