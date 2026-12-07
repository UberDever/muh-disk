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
		{DefaultRules(), true}, {Rules{MIME: "text/*"}, true}, {Rules{MIME: "text/plain"}, true},
		{Rules{MIME: "image/*"}, false}, {Rules{MIME: "image/*", MinBytes: 5}, true},
		{Rules{MinBytes: 6}, false}, {Rules{}, false},
	} {
		got, err := tc.rules.external(p, f, 5)
		if err != nil || got != tc.want {
			t.Fatalf("%+v => %v %v", tc.rules, got, err)
		}
	}
}
