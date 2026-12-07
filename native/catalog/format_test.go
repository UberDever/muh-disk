package catalog

import (
	"bytes"
	"slices"
	"testing"
)

func TestRecordCarriesTaggedVersion(t *testing.T) {
	for kind, fields := range map[byte][]string{'a': {"phone", "x", "cid", "5"}, 'b': {"photo.jpg", "cid", "5"}, 'd': {"name\nv[1B]9"}} {
		raw, err := encode(kind, fields...)
		if err != nil || !bytes.HasPrefix(raw, []byte(string(kind)+"(v[1B]2")) {
			t.Fatalf("encoded %q: %v", raw, err)
		}
		got, err := decode(raw, kind, len(fields))
		if err != nil || !slices.Equal(got, fields) {
			t.Fatalf("decoded %q: %v", got, err)
		}
	}
	for _, raw := range []string{"d([1B]x)", "# muh-disk-format 1\nd([1B]x)", "# muh-disk-format 2\nd([1B]x)", "d([1B]2[1B]x)", "d(v[1B]3[1B]x)", "d(v[1B]2v[1B]2)", "d([1B]xv[1B]2)", "d(v([1B]2)[1B]x)", "d(v[1B]2[1B]x)d(v[1B]2[1B]y)"} {
		if _, err := decode([]byte(raw), 'd', 1); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
