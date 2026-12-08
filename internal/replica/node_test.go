package replica

import (
	"strings"
	"testing"
)

const photoHash = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
const photoManifest = "bafkreict34u67mrdpwf3iqyqrs4yi7j25uiye4ugrazcrc4ijt2leuid54"
const photoPointer = "b([6B]sha256[64B]" + photoHash + "[4B]size[1B]3[4B]mime[10B]image/jpeg[8B]manifest[59B]" + photoManifest + ")\n"

func TestGitStoresCanonicalPhotoPointerAndLiteralNote(t *testing.T) {
	r := openTest(t, "phone")
	must(t, r.Add("a.jpg", strings.NewReader("abc")))
	must(t, r.Add("example.md", strings.NewReader(photoPointer)))
	must(t, r.Mark([]string{"a.jpg", "example.md"}, "Stage"))
	must(t, r.CommitSync(nil))
	entries, err := r.db.Entries("HEAD")
	must(t, err)
	for _, p := range []string{"a.jpg", "example.md"} {
		if got := string(entries[p]); got != photoPointer {
			t.Fatalf("%s: wrong Git bytes: %q", p, got)
		}
	}
	var note strings.Builder
	must(t, r.Read("example.md", &note))
	if note.String() != photoPointer {
		t.Fatal("the note was interpreted as a pointer")
	}
}

func TestReadPreview4PhotoNode(t *testing.T) {
	r := openTest(t, "tablet")
	old := []byte("\x00muh-disk/blob/1\n" + `{"Size":3,"SHA256":"` + photoHash + `","MIME":"image/jpeg","Manifest":"` + photoManifest + `"}`)
	must(t, r.db.Commit(map[string]*[]byte{"old.jpg": &old}, "tablet"))
	entries, err := r.Review()
	must(t, err)
	if len(entries) != 1 || entries[0].Size != 3 || entries[0].Kind != "Blob" {
		t.Fatal(entries)
	}
}
