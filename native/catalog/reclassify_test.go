package catalog

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestReclassifyBlobWithPeerAndLocalEdits(t *testing.T) {
	const p = "notes.txt"
	for _, tc := range []struct {
		name, peer, local, review string
		convert                   bool
	}{
		{"current", "", "initial", "modified", true},
		{"local edit", "", "locally edited", "modified", true},
		{"incoming already materialized", "from peer", "from peer", "modified", true},
		{"stale", "from peer", "initial", "", false},
		{"divergent", "from peer", "locally edited", "conflict", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root, n := setup(t)
			full := filepath.Join(root, p)
			if err := os.WriteFile(full, []byte("initial"), 0600); err != nil {
				t.Fatal(err)
			}
			paths, err := ScanWithRules(ctx, root, n, nil, Rules{MIME: "*/*"})
			if err != nil {
				t.Fatal(err)
			}
			if err = gitstore.Stage(root, paths); err != nil {
				t.Fatal(err)
			}
			if err = gitstore.Commit(root, "initial external text"); err != nil {
				t.Fatal(err)
			}
			ptr := filepath.Join(pointers, key(p))
			if tc.peer != "" {
				b := makeBlob(t, n, p, []byte(tc.peer))
				raw, err := encode('b', p, b.CID, strconv.FormatInt(b.Size, 10))
				if err != nil {
					t.Fatal(err)
				}
				if err = putRecord(root, ptr, raw); err != nil {
					t.Fatal(err)
				}
				if err = gitstore.CommitOnly(root, "peer text update", []string{ptr}); err != nil {
					t.Fatal(err)
				}
			}
			if err = os.WriteFile(full, []byte(tc.local), 0600); err != nil {
				t.Fatal(err)
			}
			before, err := readRecord(root, ptr)
			if err != nil {
				t.Fatal(err)
			}
			rules := Rules{MIME: "image/*", Reclassify: true}
			lines, err := Changes(ctx, root, rules)
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.review != "" {
				want = []string{tc.review + "\t" + p}
			}
			if !slices.Equal(lines, want) {
				t.Fatalf("review got %v want %v", lines, want)
			}
			paths, err = ScanWithRules(ctx, root, n, nil, rules)
			if (err != nil) != (tc.review == "conflict") {
				t.Fatalf("unexpected scan error: %v", err)
			}
			if tc.convert {
				if !slices.Contains(paths, p) || !slices.Contains(paths, ptr) {
					t.Fatalf("incomplete conversion: %v", paths)
				}
				if err = gitstore.Stage(root, paths); err != nil {
					t.Fatal(err)
				}
				if err = gitstore.Commit(root, "convert to ordinary Git file"); err != nil {
					t.Fatal(err)
				}
				blobs, err := List(root)
				if err != nil || len(blobs) != 0 {
					t.Fatalf("pointer survived conversion: %v %v", blobs, err)
				}
				tracked, err := gitstore.Tracked(root)
				if err != nil || !slices.Contains(tracked, p) {
					t.Fatalf("missing regular file: %v %v", tracked, err)
				}
			} else {
				if len(paths) != 0 {
					t.Fatalf("staged over a peer update: %v", paths)
				}
				now, err := readRecord(root, ptr)
				if err != nil || !bytes.Equal(before, now) {
					t.Fatalf("peer pointer changed: %q %v", now, err)
				}
				raw, err := os.ReadFile(full)
				if err != nil || string(raw) != tc.local {
					t.Fatalf("local edit changed: %q %v", raw, err)
				}
			}
		})
	}
}

func TestMarkdownRoutingIndependentOfMIMEDatabaseAndSize(t *testing.T) {
	rules := DefaultRules()
	for _, p := range []string{"a.MD", "a.markdown"} {
		for _, size := range []int64{40, 64 << 20} {
			got, err := rules.external(p, nil, size)
			if err != nil || got {
				t.Fatal(p, size, got, err)
			}
		}
	}
	for _, explicit := range []string{"text/markdown", "text/*", "*/*"} {
		rules.MIME = explicit
		got, err := rules.external("note.md", nil, 2)
		if err != nil || !got {
			t.Fatal(explicit, got, err)
		}
	}
}
