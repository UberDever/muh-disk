package replica

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"unicode/utf8"
)

const oldNodePrefix = "\x00muh-disk/blob/1\n"

// Use the 0.2 b-group and its field order. The 0.3 transfer protocol also
// needs the MIME type and the raw CID of the IPFS chunk manifest.
func marshalNode(n Node) ([]byte, error) {
	var out bytes.Buffer
	enc := beginMetadata(&out, 'b')
	for _, s := range []string{"sha256", n.SHA256, "size", strconv.FormatInt(n.Size, 10), "mime", n.MIME, "manifest", n.Manifest} {
		enc.Chunk([]byte(s))
	}
	enc.EndGroup()
	if err := enc.Finish(); err != nil {
		return nil, err
	}
	return append(out.Bytes(), '\n'), nil
}

func decodeNode(data []byte) (Node, error) {
	var n Node
	if bytes.HasPrefix(data, []byte(oldNodePrefix)) {
		err := json.Unmarshal(data[len(oldNodePrefix):], &n)
		return n, err
	}
	parts, err := metadataFields(data, 'b', 8)
	if err != nil {
		return n, err
	}
	keys := [...]string{"sha256", "size", "mime", "manifest"}
	if len(parts) != len(keys)*2 {
		return n, errors.New("invalid blob pointer field count")
	}
	for i, key := range keys {
		if string(parts[2*i]) != key {
			return n, errors.New("invalid blob pointer field " + key)
		}
	}
	n.SHA256 = string(parts[1])
	n.Size, err = strconv.ParseInt(string(parts[3]), 10, 64)
	n.MIME = string(parts[5])
	n.Manifest = string(parts[7])
	return n, err
}

// An explicit binary tag distinguishes overflow pointers from ordinary
// inline notes containing S-expressions. Git must not text-merge pointers.
const overflowPrefix = "\x00muh-disk/overflow/1\n"

func (r mimePolicy) parseNode(path string, data []byte) (Node, bool, error) {
	mime, blob := r.FileType(path)
	if !blob && bytes.HasPrefix(data, []byte(overflowPrefix)) {
		data = data[len(overflowPrefix):]
		blob = true
	}
	if !blob {
		if len(data) > noteLimit || (!r.configured && (!utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0)) {
			return Node{}, false, errors.New("invalid inline note")
		}
		return Node{}, false, nil
	}
	// A node contains four short fields. Bound the parser independently of the size of its payload.
	if len(data) > 4096 {
		return Node{}, true, errors.New("file node is too large")
	}
	n, err := decodeNode(data)
	if err != nil {
		return n, true, err
	}
	if _, err := hex.DecodeString(n.SHA256); err != nil || len(n.SHA256) != 64 || n.Size < 0 || n.MIME != mime || !validID(n.Manifest) {
		return n, true, errors.New("invalid file node")
	}
	return n, true, nil
}
