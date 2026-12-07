package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBlobListDefaultsToMissingLocalPaths(t *testing.T) {
	source, receiver := retentionPair(t)
	ctx := t.Context()
	startServer(t, source, ctx)
	startServer(t, receiver, ctx)
	const p = "album/photo.jpg"
	scheduledWrite(t, source, p, "photo")
	retentionCommand(t, source, "repo", "commit")
	retentionCommand(t, receiver, "repo", "sync")

	list := func(e *Engine, want bool, args ...string) {
		t.Helper()
		out := retentionCommand(t, e, append([]string{"blob", "list"}, args...)...)
		if strings.Contains(out, p) != want {
			t.Fatalf("list %v: %s", args, out)
		}
	}
	list(source, false)
	list(source, true, "--tag", "all")
	list(receiver, true, "--tag=pending")
	retentionCommand(t, receiver, "blob", "pull", p)
	list(receiver, false)
	list(receiver, true, "--tag", "all")
	if err := os.Remove(filepath.Join(receiver.root, p)); err != nil {
		t.Fatal(err)
	}
	list(receiver, true) // The existing ACK still refers to these bytes.
	scheduledWrite(t, receiver, p, "local edit")
	list(receiver, false)
	if bytes, err := os.ReadFile(filepath.Join(receiver.root, p)); err != nil || string(bytes) != "local edit" {
		t.Fatal(string(bytes), err)
	}
	for _, bad := range [][]string{{"--tag"}, {"all"}, {"--tag", "unknown"}, {"--tag", "all", "unused"}, {"--tag="}} {
		if _, err := receiver.Do(ctx, append([]string{"blob", "list"}, bad...)...); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}
