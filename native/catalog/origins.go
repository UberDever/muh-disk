package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"golang.org/x/sys/unix"
)

const origins = ".git/muh-disk-native/catalog/origins"
const received = ".git/muh-disk-native/catalog/received"
const quarantine = ".git/muh-disk-native/catalog/expiring"

type LocalFile struct {
	Blob
	StagedAt     time.Time
	ExpiredAt    time.Time
	Released     bool
	StageRemoved bool `json:",omitempty"`
	Expiring     bool
	Pulled       bool
}

func (f LocalFile) Retained() bool { return !f.Released && !f.StageRemoved }

func (f LocalFile) StageStatus() string {
	if f.StageRemoved {
		return "removed"
	}
	if f.Released {
		return "released after ACK"
	}
	return "staged"
}

// MarkStageRemoved retires only the selected generation. TTL and receipt
// bookkeeping still need this origin record after the archive is gone.
func MarkStageRemoved(root string, selected LocalFile) error {
	originMu.Lock()
	defer originMu.Unlock()
	s, err := readOrigin(root, selected.Blob)
	if err != nil {
		return err
	}
	if !s.StagedAt.Equal(selected.StagedAt) || !s.Moving.IsZero() {
		return fmt.Errorf("stage changed for %q; refresh and try again", selected.Path)
	}
	s.StageRemoved = true
	return saveOrigin(root, s)
}

// Origin records refer to one exact incarnation of a regular file. A missing
// identity, for example after a legacy migration, never authorizes removal.
type fileID struct {
	Dev, Ino     uint64
	Mtime, Ctime int64
	Size         int64
}

func identify(f *os.File) (fileID, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fileID{}, err
	}
	return fileID{uint64(st.Dev), uint64(st.Ino), st.Mtim.Nano(), st.Ctim.Nano(), st.Size}, nil
}

type originState struct {
	LocalFile
	Original  fileID
	Moving    time.Time
	Verified  bool
	Quiescent fileID
	CheckedAt time.Time
}

var originMu sync.Mutex

func originName(b Blob) string { return strings.TrimSuffix(key(b.Path, b.CID), ".sexp") + ".json" }

func readOrigin(root string, b Blob) (originState, error) {
	var s originState
	raw, err := readRecord(root, path.Join(origins, originName(b)))
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(raw, &s)
	if err == nil && (s.Blob != b || !s.Blob.valid() || s.StagedAt.IsZero()) {
		err = fmt.Errorf("invalid local stage record for %q", b.Path)
	}
	return s, err
}

func saveOrigin(root string, s originState) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return putRecord(root, path.Join(origins, originName(s.Blob)), raw)
}

func allOrigins(root string) ([]originState, error) {
	d, err := openDir(root, origins, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var out []originState
	for _, name := range names {
		if strings.HasPrefix(name, tempPrefix) {
			continue
		}
		raw, err := readRecordAt(d, name)
		if err != nil {
			return nil, err
		}
		var s originState
		if err = json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		if !s.Blob.valid() || name != originName(s.Blob) || s.StagedAt.IsZero() {
			return nil, fmt.Errorf("invalid local stage record %q", name)
		}
		out = append(out, s)
	}
	return out, nil
}

func LocalFiles(root string) ([]LocalFile, error) {
	originMu.Lock()
	defer originMu.Unlock()
	ss, err := allOrigins(root)
	if err != nil {
		return nil, err
	}
	var out []LocalFile
	for _, s := range ss {
		s.Expiring = !s.Moving.IsZero()
		out = append(out, s.LocalFile)
	}
	return out, nil
}

func MarkReleased(root string, b Blob) error {
	originMu.Lock()
	defer originMu.Unlock()
	s, err := readOrigin(root, b)
	if err != nil {
		return err
	}
	s.Released = true
	return saveOrigin(root, s)
}

// Called with originMu after the final file and cache copy are verified.
func forgetOriginal(root string, b Blob) error {
	if err := putRecord(root, path.Join(received, key(b.Path, b.CID)), []byte(b.CID)); err != nil {
		return err
	}
	s, err := readOrigin(root, b)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !s.Moving.IsZero() {
		return fmt.Errorf("finish pending expiry recovery for %q before pulling", b.Path)
	}
	s.Pulled = true
	return saveOrigin(root, s)
}

func wasReceived(root string, b Blob) (bool, error) {
	raw, err := readRecord(root, path.Join(received, key(b.Path, b.CID)))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if string(raw) != b.CID {
		return false, errors.New("invalid local receiver record")
	}
	return true, nil
}

func prepareOrigin(ctx context.Context, root string, n *content.Node, f *os.File, b Blob, id fileID, newEntry bool) (*originState, error) {
	originMu.Lock()
	defer originMu.Unlock()
	old, err := readOrigin(root, b)
	if err == nil {
		// Once the visible original expired, a later intentional re-add
		// starts a new lifetime. A retry of a live generation keeps its age.
		if old.ExpiredAt.IsZero() || old.Pulled || !old.Moving.IsZero() {
			return nil, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	} else if !newEntry {
		return nil, nil
	} // A matching foreign pointer does not confer ownership.
	if yes, err := wasReceived(root, b); err != nil || yes {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if err := n.StageExpected(ctx, b.CID, f); err != nil {
		return nil, err
	}
	after, err := identify(f)
	if err != nil {
		return nil, err
	}
	if after != id {
		return nil, fmt.Errorf("%q changed while staging; retry", b.Path)
	}
	return &originState{LocalFile: LocalFile{Blob: b, StagedAt: time.Now().UTC()}, Original: id}, nil
}

func saveNewOrigin(root string, s originState) error {
	originMu.Lock()
	defer originMu.Unlock()
	old, err := readOrigin(root, s.Blob)
	if err == nil {
		if old.Pulled || old.ExpiredAt.IsZero() || !old.Moving.IsZero() {
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	yes, err := wasReceived(root, s.Blob)
	if err != nil {
		return err
	}
	s.Pulled = yes
	return saveOrigin(root, s)
}

// LegacyCandidates restricts migration to local baseline evidence. Received
// CIDs remain in the regular cache, including historical local receipts.
func LegacyCandidates(root, self string, receivedPaths map[string]bool) (outgoing []Blob, protected []string, err error) {
	working, err := listFrom(root, eachRecord)
	if err != nil {
		return nil, nil, err
	}
	head, err := List(root)
	if err != nil {
		return nil, nil, err
	}
	acks, err := Receipts(root)
	if err != nil {
		return nil, nil, err
	}
	incoming := map[string]bool{}
	protect := map[string]bool{}
	for _, r := range acks {
		if r.Device == self {
			incoming[key(r.Path, r.CID)] = true
			protect[r.CID] = true
		}
	}
	seen := map[string]bool{}
	for _, b := range append(working, head...) {
		k := key(b.Path, b.CID)
		if seen[k] {
			continue
		}
		seen[k] = true
		base, err := readRecord(root, path.Join(baselines, key(b.Path)))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		if incoming[k] || receivedPaths[b.Path] || string(base) != b.CID {
			protect[b.CID] = true
			continue
		}
		outgoing = append(outgoing, b)
	}
	for c := range protect {
		protected = append(protected, c)
	}
	slices.Sort(protected)
	return outgoing, protected, nil
}

func AdoptStage(root string, b Blob, now time.Time) error {
	if !b.valid() || now.IsZero() {
		return errors.New("invalid staged origin")
	}
	originMu.Lock()
	defer originMu.Unlock()
	_, err := readOrigin(root, b)
	if err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	base, err := readRecord(root, path.Join(baselines, key(b.Path)))
	if err != nil {
		return err
	}
	if string(base) != b.CID {
		return fmt.Errorf("local baseline for %q changed since migration started", b.Path)
	}
	s := originState{LocalFile: LocalFile{Blob: b, StagedAt: now.UTC()}}
	d, err := openDir(root, path.Dir(b.Path), false)
	if err == nil {
		defer d.Close()
		f, e := openRegular(d, path.Base(b.Path))
		if e == nil {
			defer f.Close()
			id, e := identify(f)
			if e != nil {
				return e
			}
			if id.Size == b.Size {
				cid, e := content.Hash(context.Background(), f)
				if e != nil {
					return e
				}
				after, e := identify(f)
				if e != nil {
					return e
				}
				if id == after && cid == b.CID {
					s.Original = id
				}
			}
		} else if !errors.Is(e, os.ErrNotExist) && !errors.Is(e, unix.ELOOP) {
			return e
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return saveOrigin(root, s)
}
