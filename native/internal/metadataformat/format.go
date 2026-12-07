// Package metadataformat defines the shared registry independently of app releases.
package metadataformat

import (
	"errors"
	"fmt"

	sexpr "github.com/UberDever/muh-sexpr"
)

const Current = "2"
const Legacy = "1" // HTTP peers that predate the version announcement.
const HTTPHeader = "Muh-Disk-Metadata-Format"
const VersionSigil byte = 'v'

func Check(version string) error {
	if version != Current {
		return fmt.Errorf("unsupported muh-disk metadata format %.32q (expected %s); use matching releases and a format-%s repo", version, Current, Current)
	}
	return nil
}

// ParseRecord requires the first child of each record to be its tagged version.
// All remaining children are the untagged payload fields for that record kind.
func ParseRecord(raw []byte) (byte, []sexpr.Element, error) {
	doc, err := sexpr.Parse(raw)
	if err != nil {
		return 0, nil, err
	}
	if len(doc) != 1 || doc[0].Kind() != sexpr.ElementKindGroup {
		return 0, nil, errors.New("expected one metadata record")
	}
	children := doc[0].Children()
	if len(children) == 0 || children[0].Kind() != sexpr.ElementKindChunk || children[0].Sigil() != VersionSigil {
		return 0, nil, errors.New("missing version field in metadata record; for format 1 use muh-disk 0.1.6 or create a fresh format-2 repo")
	}
	if err := Check(string(children[0].Bytes())); err != nil {
		return 0, nil, err
	}
	kind, fields := doc[0].Sigil(), children[1:]
	var count int
	switch kind {
	case 'a':
		count = 4
	case 'b':
		count = 3
	case 'd':
		count = 1
	default:
		return 0, nil, errors.New("unknown metadata record kind")
	}
	if len(fields) != count {
		return 0, nil, errors.New("wrong number of metadata fields")
	}
	for _, f := range fields {
		if f.Kind() != sexpr.ElementKindChunk || f.Sigil() != 0 {
			return 0, nil, errors.New("expected untagged metadata field")
		}
	}
	return kind, fields, nil
}
