package replica

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const photoHash = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
const photoManifest = "bafkreict34u67mrdpwf3iqyqrs4yi7j25uiye4ugrazcrc4ijt2leuid54"
const legacyPointer = "b([6B]sha256[64B]" + photoHash + "[4B]size[1B]3[4B]mime[10B]image/jpeg[8B]manifest[59B]" + photoManifest + ")\n"
const photoPointer = "b([7]version[1]3[6]sha256[64]" + photoHash + "[4]size[1]3[4]mime[10]image/jpeg[8]manifest[59]" + photoManifest + ")\n"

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

func TestMetadataVersions(t *testing.T) {
	want, _, err := (mimePolicy{}).parseNode("photo.jpg", []byte(photoPointer))
	must(t, err)
	got, _, err := (mimePolicy{}).parseNode("photo.jpg", []byte(legacyPointer))
	must(t, err)
	if got != want {
		t.Fatal("old Git pointer changed identity")
	}
	for _, bad := range []string{strings.Replace(photoPointer, "version[1]3", "version[1]4", 1), strings.Replace(legacyPointer, "[64B]", "[9999B]", 1)} {
		if _, _, err := (mimePolicy{}).parseNode("photo.jpg", []byte(bad)); err == nil {
			t.Fatal("accepted invalid pointer")
		}
	}
	const path = "a[3B]b.jpg"
	old := []byte("l([10B]" + path + "[64B]" + photoHash + "[1B]0[2B][][2B]42)")
	loc, err := parseLocator(old)
	must(t, err)
	name := filepath.Join(t.TempDir(), "locator.sexpr")
	must(t, loc.save(name))
	data, err := os.ReadFile(name)
	must(t, err)
	if !strings.HasPrefix(string(data), "l([7]version[1]3") {
		t.Fatal("missing locator version")
	}
	loc, err = parseLocator(data)
	must(t, err)
	if loc.Path != path || loc.Since != 42 || string(loc.Raw) != "[]" {
		t.Fatal(loc)
	}
}
