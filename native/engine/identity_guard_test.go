package engine

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/UberDever/muh-disk/native/content"
)

func TestEngineRejectsReplacedWorktree(t *testing.T) {
	for _, replacement := range []string{"new repository", "copy with same identity"} {
		t.Run(replacement, func(t *testing.T) {
			old := testRepo(t, "photos")
			client := testRepo(t, "laptop")
			peer := content.Peer{Address: fmt.Sprintf("127.0.0.1:%d", old.view().Port), ID: old.node.ID()}
			invite := fmt.Sprintf("127.0.0.1:%d#%s", client.view().Port, client.node.ID())
			if _, err := old.Do(t.Context(), "peer", "pair", invite); err != nil {
				t.Fatal(err)
			}
			// A standalone command must also notice a replacement even if it
			// has never served an inbound request.
			standalone, err := Open(old.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { standalone.Close() })
			startServer(t, old, t.Context())
			if _, err := client.node.Head(t.Context(), peer); err != nil {
				t.Fatalf("paired client could not read original repo: %v", err)
			}

			moved := filepath.Join(filepath.Dir(old.root), "moved")
			if err := os.Rename(old.root, moved); err != nil {
				t.Fatal(err)
			}
			if replacement == "new repository" {
				if err := Create(old.root, "replacement", 0); err != nil {
					t.Fatal(err)
				}
			} else if err := os.CopyFS(old.root, os.DirFS(moved)); err != nil {
				t.Fatal(err)
			}
			fresh, err := Open(old.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { fresh.Close() })
			key, err := fresh.node.Add(t.Context(), bytes.NewReader([]byte("replacement-only file")))
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(old.statePath)
			if err != nil {
				t.Fatal(err)
			}
			var got bytes.Buffer
			if err := client.node.Write(t.Context(), key, &got, []content.Peer{peer}); err == nil || got.Len() != 0 {
				t.Error("listener for moved worktree supplied content from its replacement")
			}
			if _, err := client.node.Head(t.Context(), peer); err == nil {
				t.Error("listener for moved worktree still served its former path")
			}
			if _, err := standalone.Do(t.Context(), "repo", "update", "stale write"); err == nil {
				t.Error("moved worktree accepted a local state mutation")
			}
			after, err := os.ReadFile(old.statePath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Error("stale handle changed the replacement repository")
			}
		})
	}
}
