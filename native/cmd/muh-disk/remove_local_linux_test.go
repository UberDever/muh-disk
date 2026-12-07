package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/engine"
)

// Change the file after the CLI has printed its confirmation prompt.
type answerAfterEdit struct{ path string }

func (a answerAfterEdit) Read(b []byte) (int, error) {
	if err := os.WriteFile(a.path, []byte("EDIT"), 0600); err != nil {
		return 0, err
	}
	return copy(b, "yes\n"), nil
}

func TestRemoveLocalCommand(t *testing.T) {
	for _, mode := range []string{"standalone", "daemon"} {
		t.Run(mode, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "repo")
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := l.Addr().(*net.TCPAddr).Port
			l.Close()
			if err = engine.Create(root, "device", port); err != nil {
				t.Fatal(err)
			}
			addr, err := controlAddress(root)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if mode == "daemon" {
				done := make(chan error, 1)
				go func() { done <- daemon(ctx, root, addr, io.Discard, nil) }()
				for {
					if _, served, _ := localRequest(ctx, addr, []string{"daemon", "status"}); served {
						break
					}
					select {
					case err := <-done:
						t.Fatalf("daemon stopped: %v", err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(5 * time.Millisecond):
					}
				}
				defer func() {
					cancel()
					if err := <-done; err != nil {
						t.Error(err)
					}
				}()
			}
			const p = "new note.md"
			path := filepath.Join(root, p)
			other := filepath.Join(root, "other")
			for _, file := range []string{path, other} {
				if err = os.WriteFile(file, []byte("note"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out, diag bytes.Buffer
			if err := removeLocal(ctx, root, addr, p, false, strings.NewReader("n\n"), &diag, &out); err == nil {
				t.Fatal("cancelled removal succeeded")
			}
			if !strings.Contains(diag.String(), path) || !strings.Contains(diag.String(), "added") {
				t.Fatalf("missing reviewed path or status: %q", diag.String())
			}
			if err := removeLocal(ctx, root, addr, p, false, answerAfterEdit{path}, &diag, &out); err == nil {
				t.Fatal("removed file edited after prompt")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "EDIT" {
				t.Fatalf("stale confirmation changed file: %q %v", got, err)
			}
			if err := run(ctx, []string{"-C", root, "repo", "remove-local", p, "--yes"}, &out, &diag); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(other); err != nil || string(got) != "note" {
				t.Fatalf("other path changed: %q %v", got, err)
			}
			if !strings.Contains(out.String(), p) {
				t.Fatal(out.String())
			}
			if err := run(ctx, []string{"-C", root, "repo", "remove-local", "other", "second", "--yes"}, &out, &diag); err == nil {
				t.Fatal("accepted multiple paths")
			}
		})
	}
}
