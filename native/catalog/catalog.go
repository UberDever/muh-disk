package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
	"github.com/UberDever/muh-disk/native/internal/metadataformat"
	sexpr "github.com/UberDever/muh-sexpr"
)

type Blob struct {
	Path string
	CID  string
	Size int64
}

type Receipt struct {
	Device string
	Blob
}

const (
	pointers   = ".muh-disk/blobs"
	receipts   = ".muh-disk/receipts"
	tombstones = ".muh-disk/deleted"
)

func key(fields ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	return hex.EncodeToString(sum[:]) + ".sexp"
}

func encode(kind byte, fields ...string) ([]byte, error) {
	var out bytes.Buffer
	enc := sexpr.NewEncoder(&out)
	enc.BeginGroupWithSigil(kind)
	enc.ChunkWithSigil(metadataformat.VersionSigil, []byte(metadataformat.Current))
	for _, s := range fields {
		enc.Chunk([]byte(s))
	}
	enc.EndGroup()
	if err := enc.Finish(); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func decode(raw []byte, kind byte, count int) ([]string, error) {
	got, fields, err := metadataformat.ParseRecord(raw)
	if err != nil {
		return nil, err
	}
	if got != kind || len(fields) != count {
		return nil, errors.New("unexpected catalog record kind or field count")
	}
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = string(f.Bytes())
	}
	return out, nil
}

func (b Blob) valid() bool      { return safePath(b.Path) && content.ValidCID(b.CID) && b.Size >= 0 }
func validDevice(s string) bool { return s != "" && len(s) <= 1024 && !strings.ContainsRune(s, 0) }

func fieldsBlob(f []string) (Blob, error) {
	size, err := strconv.ParseInt(f[2], 10, 64)
	b := Blob{Path: f[0], CID: f[1], Size: size}
	if err != nil || !b.valid() {
		return Blob{}, errors.New("invalid path, CID, or size in blob metadata")
	}
	return b, nil
}

func pointerRecord(name string, raw []byte) (Blob, error) {
	fields, err := decode(raw, 'b', 3)
	if err != nil {
		return Blob{}, err
	}
	return checkedPointer(name, fields)
}

func checkedPointer(name string, fields []string) (Blob, error) {
	b, err := fieldsBlob(fields)
	if err != nil {
		return Blob{}, err
	}
	if name != key(b.Path) {
		return Blob{}, errors.New("pointer filename mismatch")
	}
	return b, nil
}

func eachRecord(root, dir string, visit func(string, []byte) error) error {
	d, err := openDir(root, dir, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return err
	}
	slices.Sort(names)
	for _, name := range names {
		if strings.HasPrefix(name, tempPrefix) {
			continue
		}
		if len(name) != 69 || !strings.HasSuffix(name, ".sexp") {
			return fmt.Errorf("unexpected catalog entry %q in %s", name, dir)
		}
		p := path.Join(dir, name)
		raw, err := readRecordAt(d, name)
		if err == nil {
			err = visit(name, raw)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

func committedRecords(root, dir string, visit func(string, []byte) error) error {
	files, err := gitstore.FilesAtHead(root, dir)
	if err != nil {
		return err
	}
	for name, raw := range files {
		if err := visit(name, raw); err != nil {
			return fmt.Errorf("%s/%s: %w", dir, name, err)
		}
	}
	return nil
}

func List(root string) ([]Blob, error) { return listFrom(root, committedRecords) }

func listFrom(root string, read func(string, string, func(string, []byte) error) error) ([]Blob, error) {
	var out []Blob
	err := read(root, pointers, func(name string, raw []byte) error {
		b, err := pointerRecord(name, raw)
		if err != nil {
			return err
		}
		out = append(out, b)
		return nil
	})
	slices.SortFunc(out, func(a, b Blob) int { return strings.Compare(a.Path, b.Path) })
	return out, err
}

// AcceptedBlobs returns the exact versions in the live Git index. A pointer
// staged for removal or replacement preserves its old materialized original.
func AcceptedBlobs(root string) (map[Blob]bool, error) {
	records, err := gitstore.FilesAtIndex(root, pointers)
	if err != nil {
		return nil, err
	}
	accepted := make(map[Blob]bool, len(records))
	for name, raw := range records {
		b, err := pointerRecord(name, raw)
		if err != nil {
			return nil, err
		}
		accepted[b] = true
	}
	return accepted, nil
}

func ACK(root, device string, b Blob) (string, error) {
	if !validDevice(device) || !b.valid() {
		return "", errors.New("invalid device or blob in receipt")
	}
	p := path.Join(receipts, key(device, b.Path, b.CID))
	fields := []string{device, b.Path, b.CID, strconv.FormatInt(b.Size, 10)}
	// Repeated deliveries retain the original receipt, including its legacy encoding.
	previous, err := readRecord(root, p)
	if err == nil {
		stored, err := decode(previous, 'a', len(fields))
		if err != nil {
			return "", err
		}
		if !slices.Equal(stored, fields) {
			return "", errors.New("existing receipt differs from verified delivery")
		}
		return p, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	raw, err := encode('a', fields...)
	if err == nil {
		err = putRecord(root, p, raw)
	}
	return p, err
}

func Receipts(root string) ([]Receipt, error) {
	var out []Receipt
	err := committedRecords(root, receipts, func(name string, raw []byte) error {
		f, err := decode(raw, 'a', 4)
		if err != nil {
			return err
		}
		b, err := fieldsBlob(f[1:])
		if err != nil {
			return err
		}
		if !validDevice(f[0]) || name != key(f[0], b.Path, b.CID) {
			return errors.New("invalid receipt identity")
		}
		out = append(out, Receipt{Device: f[0], Blob: b})
		return nil
	})
	slices.SortFunc(out, func(a, b Receipt) int {
		if c := strings.Compare(a.Device, b.Device); c != 0 {
			return c
		}
		if c := strings.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return strings.Compare(a.CID, b.CID)
	})
	return out, err
}
