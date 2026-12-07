package engine

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestSyncResultReportsHistoryAndActualPublications(t *testing.T) {
	a, b := retentionPair(t)
	startServer(t, a, t.Context())
	startServer(t, b, t.Context())

	if got := retentionCommand(t, a, "repo", "sync"); got != "No metadata changes (empty repo)." {
		t.Fatalf("empty sync: %s", got)
	}
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(a.root, "note.txt"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	head := func() string {
		t.Helper()
		h, err := gitstore.Head(a.root)
		if err != nil {
			t.Fatal(err)
		}
		return commitLabel(h)
	}
	write("first")
	created := retentionCommand(t, a, "repo", "commit")
	first := head()
	want := fmt.Sprintf("Local history changed from empty repo to %s. Published to 1 peer.", first)
	if created != want {
		t.Fatalf("first commit: %s", created)
	}
	if got := retentionCommand(t, b, "repo", "sync"); got != want {
		t.Fatalf("fast-forward and publish: %s", got)
	}
	retentionCommand(t, a, "repo", "fetch")
	write("second")
	out := retentionCommand(t, a, "repo", "commit")
	second := head()
	if want := fmt.Sprintf("Local history changed from %s to %s. Published to 1 peer.", first, second); out != want {
		t.Fatalf("second commit: %s", out)
	}
	retentionCommand(t, a, "repo", "reset", b.node.ID())
	if got := head(); got != first {
		t.Fatalf("reset kept unexpected commit %s", got)
	}
	if got := retentionCommand(t, a, "repo", "push"); got != "Local history unchanged ("+first+"). Published to 1 peer." {
		t.Fatalf("publication of old tip after reset: %s", got)
	}
	if got := retentionCommand(t, a, "repo", "push"); got != "No metadata changes ("+first+")." {
		t.Fatalf("duplicate publication: %s", got)
	}
}

func TestSyncResultReportsPartialProgressAndPendingWork(t *testing.T) {
	a, b := retentionPair(t)
	c := testRepo(t, "tablet")
	retentionCommand(t, a, "peer", "pair", fmt.Sprintf("127.0.0.1:%d#%s", c.view().Port, c.node.ID()))
	retentionCommand(t, c, "peer", "pair", fmt.Sprintf("127.0.0.1:%d#%s", a.view().Port, a.node.ID()))
	startServer(t, a, t.Context())
	startServer(t, b, t.Context())
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", c.view().Port))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.ServeListener(ctx, ln) }()
	retentionCommand(t, a, "repo", "sync")
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// A local Git commit does not schedule an automatic peer fetch or push.
	if err := os.WriteFile(filepath.Join(a.root, "data.txt"), []byte("committed locally"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gitstore.Stage(a.root, []string{"data.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := gitstore.Commit(a.root, "Local change"); err != nil {
		t.Fatal(err)
	}
	tip, err := gitstore.Head(a.root)
	if err != nil {
		t.Fatal(err)
	}
	got, pushErr := a.Do(t.Context(), "repo", "push")
	if pushErr == nil || !a.view().Push || got != "Local history unchanged ("+commitLabel(tip)+"). Published to 1 peer. Metadata work remains pending. See repo status." {
		t.Fatalf("partial publish: %s (%v)", got, pushErr)
	}
	// The receiver can integrate the first peer while the third is offline.
	retentionCommand(t, b, "peer", "pair", fmt.Sprintf("127.0.0.1:%d#%s", c.view().Port, c.node.ID()))
	got, fetchErr := b.Do(t.Context(), "repo", "sync")
	if fetchErr == nil || !b.view().Fetch || !strings.Contains(got, "changed from empty repo to "+commitLabel(tip)+".") || !strings.Contains(got, "remains pending") {
		t.Fatalf("partial fetch: %s (%v)", got, fetchErr)
	}
	startServer(t, c, t.Context())
	if got := retentionCommand(t, a, "repo", "push"); got != "Local history unchanged ("+commitLabel(tip)+"). Published to 1 peer." {
		t.Fatalf("retry should publish only to the remaining peer: %s", got)
	}
	if err := os.WriteFile(filepath.Join(a.root, "data.txt"), []byte("second revision"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := retentionCommand(t, a, "repo", "commit"); !strings.HasSuffix(got, "Published to 2 peers.") {
		t.Fatalf("new tip should publish to both peers: %s", got)
	}
}
