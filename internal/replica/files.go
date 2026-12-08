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

const nodePrefix = "\x00muh-disk/blob/1\n"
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
	return p != "" && p != "." && p != ".." && utf8.ValidString(p) && len(p) <= 2048 && path.Clean(p) == p && !path.IsAbs(p) && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\\\x00\r\n") && !strings.Contains("/"+strings.ToLower(p)+"/", "/.git/") && !strings.Contains("/"+strings.ToLower(p)+"/", "/.muh-disk/")
}
func atomicWrite(p string, b []byte) error {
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
		e = installTemp(f.Name(), p)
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
func parseNode(b []byte) (Node, bool, error) {
	var n Node
	if !bytes.HasPrefix(b, []byte(nodePrefix)) {
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 || len(b) > noteLimit {
			return n, false, errors.New("invalid inline note")
		}
		return n, false, nil
	}
	e := json.Unmarshal(b[len(nodePrefix):], &n)
	if _, err := hex.DecodeString(n.SHA256); err != nil || len(n.SHA256) != 64 || n.Size < 0 || !validID(n.Manifest) {
		return n, true, errors.New("invalid file node")
	}
	return n, true, e
}
func encodeBlob(dir, p string, src io.Reader) ([]byte, error) {
	h := sha256.New()
	reader := io.TeeReader(src, h)
	typ, _ := FileType(p)
	n := Node{MIME: typ}
	blocks := []string{}
	buf := make([]byte, chunkSize)
	for {
		count, e := io.ReadFull(reader, buf)
		if e != nil && e != io.EOF && e != io.ErrUnexpectedEOF {
			return nil, e
		}
		if count > 0 {
			id, err := putBlock(dir, buf[:count])
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, id)
			n.Size += int64(count)
		}
		if e != nil {
			break
		}
	}
	manifest, e := json.Marshal(blocks)
	if e != nil {
		return nil, e
	}
	if len(manifest) > 8<<20 {
		return nil, errors.New("blob manifest exceeds 8 MiB")
	}
	n.Manifest, e = putBlock(dir, manifest)
	if e != nil {
		return nil, e
	}
	n.SHA256 = hex.EncodeToString(h.Sum(nil))
	b, e := json.Marshal(n)
	return append([]byte(nodePrefix), b...), e
}
func readLimit(r io.Reader, max int64) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, max+1))
	if int64(len(b)) > max {
		return nil, fmt.Errorf("input exceeds %d bytes", max)
	}
	return b, e
}
