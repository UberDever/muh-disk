package engine

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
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

func TestClosedEngineCannotOverwriteReopenedRepo(t *testing.T) {
	if args := flag.Args(); len(args) == 2 && args[0] == "reopen" {
		current, err := Open(args[1])
		if err != nil {
			t.Fatal(err)
		}
		defer current.Close()
		if _, err := current.Do(t.Context(), "repo", "update", "new owner"); err != nil {
			t.Fatal(err)
		}
		return
	}
	old := testRepo(t, "former")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for range 32 {
		if err := old.lock(cancelled); !errors.Is(err, context.Canceled) {
			if err == nil {
				old.unlock()
			}
			t.Fatalf("cancelled admission: %v", err)
		}
	}

	// Hold an admitted state write across shutdown. The second process must see
	// its completed checkpoint before changing state through the same path.
	writing, release := make(chan struct{}), make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- old.update(func(r *record) {
			close(writing)
			<-release
			r.Name = "last checkpoint"
		})
	}()
	<-writing
	stopped := make(chan error, 1)
	go func() { stopped <- old.Close() }()
	<-old.serviceCtx.Done()
	select {
	case <-stopped:
		close(release)
		t.Fatal("Close returned before the admitted writer")
	default:
	}
	close(release)
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	last, err := readRecord(old.statePath)
	if err != nil || last.Name != "last checkpoint" {
		t.Fatalf("lost checkpoint: %q, %v", last.Name, err)
	}

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestClosedEngineCannotOverwriteReopenedRepo$", "--", "reopen", old.root)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("second owner: %s (%v)", output, err)
	}
	if err := old.QueueWork(WorkRequest{Action: "fetch"}); !errors.Is(err, errRepoClosed) {
		t.Fatalf("closed queue: %v", err)
	}
	for _, args := range [][]string{{"repo", "update", "stale owner"}, {"schedule", "set", "12:00"}} {
		if _, err := old.Do(t.Context(), args...); !errors.Is(err, errRepoClosed) {
			t.Fatalf("closed %v: %v", args, err)
		}
	}
	saved, err := readRecord(old.statePath)
	if err != nil || saved.Name != "new owner" || len(saved.Requests) != 0 || saved.Schedule.At != "" {
		t.Fatalf("new owner's state was not preserved: %+v, %v", saved, err)
	}
}
