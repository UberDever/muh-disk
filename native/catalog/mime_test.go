package catalog

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestValidMIMERules(t *testing.T) {
	got, err := MIMERules("image/PNG, application/vnd.example+json, IMAGE/*, */*")
	if err != nil || !slices.Equal(got, []string{"image/png", "application/vnd.example+json", "image/*", "*/*"}) {
		t.Fatalf("%v %v", got, err)
	}
	for _, v := range []string{"image", "*/json", "image/j*", "image/", "image/png; q=1", "image//x", "image/png,", "image/png, IMAGE/PNG"} {
		if _, err := MIMERules(v); err == nil {
			t.Fatalf("invalid input accepted: %q", v)
		}
	}
}

func TestAllMIMEAndSizeThreshold(t *testing.T) {
	p := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(p, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, tc := range []struct {
		rules Rules
		want  bool
	}{
		{DefaultRules(), false}, {Rules{MIME: "*/*"}, true}, {Rules{MIME: "text/*"}, true}, {Rules{MIME: "text/plain"}, true},
		{Rules{MIME: "image/*"}, false}, {Rules{MIME: "image/*", MinBytes: 5}, true},
		{Rules{MinBytes: 6}, false}, {Rules{}, false},
	} {
		got, err := tc.rules.external(p, f, 5)
		if err != nil || got != tc.want {
			t.Fatalf("%+v => %v %v", tc.rules, got, err)
		}
	}
}

func TestDefaultRulesRouteMediaAndLargeFiles(t *testing.T) {
	rules := DefaultRules()
	if rules.MinBytes != 8<<20 {
		t.Fatalf("new repo threshold %d", rules.MinBytes)
	}
	f, err := os.CreateTemp(t.TempDir(), "sample")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.Write([]byte{0, 1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path string
		size int64
		want bool
	}{
		{"photo.jpg", 4, true}, {"clip.mp4", 4, true}, {"track.mp3", 4, true},
		{"unknown-binary", 4, true}, {"note.txt", rules.MinBytes - 1, false},
		{"note.txt", rules.MinBytes, true}, {"document.pdf", 32, false},
	} {
		got, err := rules.external(test.path, f, test.size)
		if err != nil || got != test.want {
			t.Errorf("%s (%d bytes): blob = %t, %v, want %t", test.path, test.size, got, err, test.want)
		}
	}
}
