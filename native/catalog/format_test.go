package catalog

import (
	"bytes"
	"slices"
	"testing"

	"github.com/UberDever/muh-disk/native/internal/metadataformat"
	sexpr "github.com/UberDever/muh-sexpr"
)

func TestRecordFormatAcrossGenerations(t *testing.T) {
	for kind, fields := range map[byte][]string{'b': {"photo.jpg", "cid", "5"}, 'd': {"name\n# muh-disk-format 9"}, 'a': {"device", "photo.jpg", "cid", "5"}} {
		raw, err := encode(kind, fields...)
		if err != nil || !bytes.HasPrefix(raw, []byte(metadataformat.Preamble)) {
			t.Fatalf("encoded %q: %v", raw, err)
		}
		// The decoder in releases through 0.1.5 reads the same group and fields.
		elements, err := sexpr.Parse(raw)
		if err != nil || len(elements) != 1 || elements[0].Sigil() != kind || len(elements[0].Children()) != len(fields) {
			t.Fatalf("legacy reader: %v", err)
		}
		original := bytes.TrimPrefix(raw, []byte(metadataformat.Preamble))
		for _, record := range [][]byte{raw, original} {
			got, err := decode(record, kind, len(fields))
			if err != nil || !slices.Equal(got, fields) {
				t.Fatalf("decoded %q: %v", got, err)
			}
		}
		for _, header := range []string{"# muh-disk-format 2\n", "# muh-disk-format\n", " # ordinary comment\n" + metadataformat.Preamble + metadataformat.Preamble} {
			if _, err := decode(append([]byte(header), original...), kind, len(fields)); err == nil {
				t.Fatalf("accepted %q", header)
			}
		}
	}
}
