package replica

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"unicode/utf8"

	sexpr "github.com/UberDever/muh-sexpr"
)

const oldNodePrefix = "\x00muh-disk/blob/1\n"

// Use the 0.2 b-group and its field order. The 0.3 transfer protocol also
// needs the MIME type and the raw CID of the IPFS chunk manifest.
func marshalNode(n Node) ([]byte, error) {
	var out bytes.Buffer
	enc := sexpr.NewEncoder(&out)
	enc.BeginGroupWithSigil('b')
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
	values, err := sexpr.Parse(data)
	if err != nil {
		return n, err
	}
	if len(values) != 1 || values[0].Kind() != sexpr.ElementKindGroup || values[0].Sigil() != 'b' {
		return n, errors.New("expected a muh-sexpr blob pointer")
	}
	parts := values[0].Children()
	keys := [...]string{"sha256", "size", "mime", "manifest"}
	if len(parts) != len(keys)*2 {
		return n, errors.New("invalid blob pointer field count")
	}
	for i, key := range keys {
		k, v := parts[2*i], parts[2*i+1]
		if k.Kind() != sexpr.ElementKindChunk || string(k.Bytes()) != key || v.Kind() != sexpr.ElementKindChunk {
			return n, errors.New("invalid blob pointer field " + key)
		}
	}
	n.SHA256 = string(parts[1].Bytes())
	n.Size, err = strconv.ParseInt(string(parts[3].Bytes()), 10, 64)
	n.MIME = string(parts[5].Bytes())
	n.Manifest = string(parts[7].Bytes())
	return n, err
}

func parseNode(path string, data []byte) (Node, bool, error) {
	mime, blob := FileType(path)
	if !blob {
		if len(data) > noteLimit || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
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
