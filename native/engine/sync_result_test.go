package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestSyncResultReportsHistoryAndActualPublications(t *testing.T) {
	a, b := onlinePair(t)

	if got := retentionCommand(t, a, "repo", "sync"); got != "No metadata changes (empty repo)." {
		t.Fatalf("empty sync: %s", got)
	}
	head := func() string {
		t.Helper()
		h, err := gitstore.Head(a.root)
		check(t, err)
		return commitLabel(h)
	}
	scheduledWrite(t, a, "note.txt", "first")
	created := retentionCommand(t, a, "repo", "commit")
	first := head()
	want := fmt.Sprintf("Local history changed from empty repo to %s. Published to pixel.", first)
	if created != want {
		t.Fatalf("first commit: %s", created)
	}
	if got := retentionCommand(t, b, "repo", "sync"); got != strings.Replace(want, "pixel", "laptop", 1) {
		t.Fatalf("fast-forward and publish: %s", got)
	}
	retentionCommand(t, a, "repo", "fetch")
	scheduledWrite(t, a, "note.txt", "second")
	out := retentionCommand(t, a, "repo", "commit")
	second := head()
	if want := fmt.Sprintf("Local history changed from %s to %s. Published to pixel.", first, second); out != want {
		t.Fatalf("second commit: %s", out)
	}
	retentionCommand(t, a, "repo", "reset", b.node.ID())
	if got := head(); got != first {
		t.Fatalf("reset kept unexpected commit %s", got)
	}
	if got := retentionCommand(t, a, "repo", "push"); got != "Local history unchanged ("+first+"). Published to pixel." {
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
	check(t, err)
	done := make(chan error, 1)
	go func() { done <- c.ServeListener(ctx, ln) }()
	retentionCommand(t, a, "repo", "sync")
	stop()
	check(t, <-done)

	// A local Git commit does not schedule an automatic peer fetch or push.
	scheduledWrite(t, a, "data.txt", "committed locally")
	check(t, gitstore.Stage(a.root, []string{"data.txt"}))
	check(t, gitstore.Commit(a.root, "Local change"))
	tip, err := gitstore.Head(a.root)
	check(t, err)
	got, pushErr := a.Do(t.Context(), "repo", "push")
	if pushErr == nil || !a.view().Push || got != "Local history unchanged ("+commitLabel(tip)+"). Published to pixel. Metadata work remains pending. See repo job list." {
		t.Fatalf("partial publish: %s (%v)", got, pushErr)
	}
	// The receiver can integrate the first peer while the third is offline.
	retentionCommand(t, b, "peer", "pair", fmt.Sprintf("127.0.0.1:%d#%s", c.view().Port, c.node.ID()))
	got, fetchErr := b.Do(t.Context(), "repo", "sync")
	if fetchErr == nil || !b.view().Fetch || !strings.Contains(got, "changed from empty repo to "+commitLabel(tip)+".") || !strings.Contains(got, "remains pending") {
		t.Fatalf("partial fetch: %s (%v)", got, fetchErr)
	}
	startServer(t, c, t.Context())
	if got := retentionCommand(t, a, "repo", "push"); got != "Local history unchanged ("+commitLabel(tip)+"). Published to tablet." {
		t.Fatalf("retry should publish only to the remaining peer: %s", got)
	}
	scheduledWrite(t, a, "data.txt", "second revision")
	if got := retentionCommand(t, a, "repo", "commit"); !strings.HasSuffix(got, "Published to pixel, tablet.") {
		t.Fatalf("new tip should publish to both peers: %s", got)
	}
}

func TestPublishedGitDeletionUpdatesCleanReceivers(t *testing.T) {
	pc, phone := onlinePair(t)
	tablet := testRepo(t, "tablet")
	for _, pair := range [][2]*Engine{{pc, tablet}, {tablet, pc}} {
		other := pair[1]
		retentionCommand(t, pair[0], "peer", "pair", fmt.Sprintf("127.0.0.1:%d#%s", other.view().Port, other.node.ID()))
	}
	startServer(t, tablet, t.Context())
	const path = "notes/old.txt"
	for _, dst := range []*Engine{pc, tablet} {
		scheduledWrite(t, dst, path, "original")
	}
	retentionCommand(t, pc, "repo", "commit")
	for _, dst := range []*Engine{phone, tablet} {
		_, err := dst.ReceivePublished(t.Context())
		check(t, err)
		original(t, dst, path, []byte("original"))
	}
	// The tablet already had an identical file when it first received the commit.
	// An unrelated matching addition also exercises the adjusted checkout index.
	for _, dst := range []*Engine{pc, tablet} {
		scheduledWrite(t, dst, "other.txt", "same")
	}
	check(t, os.Remove(filepath.Join(pc.root, path)))
	retentionCommand(t, pc, "repo", "commit", "--delete", path)
	for _, dst := range []*Engine{phone, tablet} {
		_, err := dst.ReceivePublished(t.Context())
		check(t, err)
		original(t, dst, path, nil)
		original(t, dst, "other.txt", []byte("same"))
	}
	scheduledWrite(t, tablet, "other.txt", "local edit")
	check(t, os.Remove(filepath.Join(pc.root, "other.txt")))
	retentionCommand(t, pc, "repo", "commit", "--delete", "other.txt")
	_, err := tablet.ReceivePublished(t.Context())
	if !errors.Is(err, gitstore.ErrNeedsReview) {
		t.Fatalf("want review for local edit, got %v", err)
	}
	original(t, tablet, "other.txt", []byte("local edit"))
}
