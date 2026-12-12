package replica

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/ipfs/go-cid"
	mh "github.com/multiformats/go-multihash"
)

const chunkSize = 256 << 10
const noteLimit = 1 << 20

type Node struct {
	Size                   int64
	SHA256, MIME, Manifest string
}
type File struct {
	Path, Kind, State string
	Size              int64
}

func safePath(p string) bool {
	for _, name := range strings.Split(p, "/") {
		if transferTempName(name) {
			return false
		}
	}
	return p != "" && p != "." && p != ".." && utf8.ValidString(p) && len(p) <= 2048 && path.Clean(p) == p && !path.IsAbs(p) && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\\\x00\r\n") && !strings.Contains("/"+strings.ToLower(p)+"/", "/.git/") && !strings.Contains("/"+strings.ToLower(p)+"/", "/.muh-disk/")
}
func atomicWrite(p string, b []byte) error {
	return atomicPublish(p, b, installTemp)
}

func atomicPublish(p string, b []byte, publish func(string, string) error) error {
	f, e := os.CreateTemp(filepath.Dir(p), ".write-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e == nil {
		e = publish(f.Name(), p)
	}
	return e
}

// A checkpoint can refer to this file after the rename survives a restart.
func installTemp(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(to))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func blockID(b []byte) string {
	sum, _ := mh.Sum(b, mh.SHA2_256, 32)
	return cid.NewCidV1(cid.Raw, sum).String()
}
func validID(s string) bool {
	id, e := cid.Decode(s)
	return e == nil && id.Version() == 1 && id.Type() == cid.Raw && id.Prefix().MhType == mh.SHA2_256 && id.Prefix().MhLength == 32 && id.String() == s
}
func putBlock(dir string, b []byte) (string, error) {
	id := blockID(b)
	p := filepath.Join(dir, id)
	if _, e := os.Stat(p); e == nil {
		return id, nil
	}
	return id, atomicWrite(p, b)
}

const manifestLimit = 8 << 20

// Raw SHA-256 CID (59 characters), two quotes and a separator.
const maxBlobSize = ((manifestLimit - 1) / 62) * chunkSize

// The wire manifest is the same JSON array of raw CIDs used by preview 4.
// Shared folders only hash chunks. A private legacy replica also saves them.
func (r mimePolicy) describeBlob(p string, src io.Reader, legacyBlocks string) (Node, []byte, error) {
	h := sha256.New()
	reader := io.TeeReader(src, h)
	typ, _ := r.FileType(p)
	n := Node{MIME: typ}
	ids := []string{}
	buf := make([]byte, chunkSize)
	for {
		count, e := io.ReadFull(reader, buf)
		if e != nil && e != io.EOF && e != io.ErrUnexpectedEOF {
			return Node{}, nil, e
		}
		if count > 0 {
			var id string
			if legacyBlocks == "" {
				id = blockID(buf[:count])
			} else {
				var err error
				if id, err = putBlock(legacyBlocks, buf[:count]); err != nil {
					return Node{}, nil, err
				}
			}
			ids = append(ids, id)
			n.Size += int64(count)
			if len(ids)*(len(id)+3)+1 > manifestLimit {
				return Node{}, nil, errors.New("blob manifest exceeds 8 MiB")
			}
		}
		if e != nil {
			break
		}
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return Node{}, nil, err
	}
	n.Manifest = blockID(raw)
	n.SHA256 = hex.EncodeToString(h.Sum(nil))
	return n, raw, nil
}

// Probe at most one byte past the inline limit. Replay that prefix to the
// chunker without reopening the file or duplicating writes to a tee.
func (r mimePolicy) encodeEntry(p string, src io.Reader, dir string) ([]byte, Node, []byte, error) {
	_, byType := r.FileType(p)
	if !byType {
		b, err := io.ReadAll(io.LimitReader(src, noteLimit+1))
		if err != nil {
			return nil, Node{}, nil, err
		}
		if len(b) <= noteLimit && !bytes.HasPrefix(b, []byte(overflowPrefix)) {
			if _, _, err := r.parseNode(p, b); err != nil {
				return nil, Node{}, nil, fmt.Errorf("%s must contain UTF-8 text", p)
			}
			return b, Node{}, nil, nil
		}
		src = io.MultiReader(bytes.NewReader(b), src)
	}
	n, raw, err := r.describeBlob(p, src, dir)
	if err != nil {
		return nil, Node{}, nil, err
	}
	if dir != "" {
		if _, err = putBlock(dir, raw); err != nil {
			return nil, Node{}, nil, err
		}
	}
	data, err := marshalNode(n)
	if !byType {
		data = append([]byte(overflowPrefix), data...)
	}
	return data, n, raw, err
}

func (r mimePolicy) encodeBlob(dir, p string, src io.Reader) ([]byte, error) {
	b, _, _, err := r.encodeEntry(p, src, dir)
	return b, err
}
func readLimit(r io.Reader, max int64) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, max+1))
	if int64(len(b)) > max {
		return nil, fmt.Errorf("input exceeds %d bytes", max)
	}
	return b, e
}
