package replica

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"

	sexpr "github.com/UberDever/muh-sexpr"
)

const metadataVersion = "3"

func beginMetadata(out *bytes.Buffer, sigil byte) *sexpr.Encoder {
	enc := sexpr.NewEncoder(out)
	enc.BeginGroupWithSigil(sigil)
	enc.Chunk([]byte("version"))
	enc.Chunk([]byte(metadataVersion))
	return enc
}

func metadataFields(data []byte, sigil byte, limit int) ([][]byte, error) {
	// Previous writers always emitted a flat group of [nB] chunks.
	// In the new codec [nB] is a sentinel, so dispatch before parsing.
	if len(data) >= 3 && data[0] == sigil && data[1] == '(' && data[2] == '[' {
		header, _, ok := bytes.Cut(data[3:], []byte("]"))
		if ok && bytes.HasSuffix(header, []byte("B")) {
			return legacyFields(data[2:], limit)
		}
	}
	values, err := sexpr.Parse(data)
	if err != nil {
		return nil, err
	}
	if len(values) != 1 || values[0].Kind() != sexpr.ElementKindGroup || values[0].Sigil() != sigil {
		return nil, errors.New("invalid metadata group")
	}
	children := values[0].Children()
	if len(children) < 2 || len(children) > limit+2 {
		return nil, errors.New("invalid metadata field count")
	}
	fields := make([][]byte, len(children))
	for i, child := range children {
		if child.Kind() != sexpr.ElementKindChunk || child.Sigil() != 0 {
			return nil, errors.New("invalid metadata field")
		}
		fields[i] = child.Bytes()
	}
	if string(fields[0]) != "version" || string(fields[1]) != metadataVersion {
		return nil, errors.New("unsupported metadata version")
	}
	return fields[2:], nil
}

// Skip payloads by length. A path or manifest can contain old header syntax.
func legacyFields(data []byte, limit int) ([][]byte, error) {
	var fields [][]byte
	for len(data) > 0 && data[0] == '[' && len(fields) < limit {
		end := bytes.IndexByte(data, ']')
		if end < 3 || data[end-1] != 'B' {
			return nil, errors.New("invalid legacy length")
		}
		size, err := strconv.ParseUint(string(data[1:end-1]), 10, 63)
		data = data[end+1:]
		if err != nil || size > uint64(len(data)) {
			return nil, errors.New("invalid legacy payload")
		}
		fields = append(fields, data[:size])
		data = data[size:]
	}
	if !bytes.Equal(bytes.TrimSpace(data), []byte(")")) {
		return nil, fmt.Errorf("invalid legacy metadata after %d fields", len(fields))
	}
	return fields, nil
}
