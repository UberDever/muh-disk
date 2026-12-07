package engine

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/gitstore"
)

func scheduledWrite(t *testing.T, e *Engine, name, value string) {
	t.Helper()
	p := filepath.Join(e.root, name)
	check(t, os.MkdirAll(filepath.Dir(p), 0700))
	check(t, os.WriteFile(p, []byte(value), 0600))
}
func scheduledExport(t *testing.T, e *Engine) (string, *bytes.Buffer) {
	t.Helper()
	tip, err := gitstore.Head(e.root)
	check(t, err)
	var buf bytes.Buffer
	check(t, gitstore.Export(e.root, &buf))
	return tip, &buf
}
func scheduledHeadCopy(t *testing.T, e *Engine) *Engine {
	t.Helper()
	dst := testRepo(t, "committed")
	tip, buf := scheduledExport(t, e)
	check(t, gitstore.Integrate(dst.root, e.node.ID(), tip, buf))
	return dst
}

func TestAdditionsScheduleKeepsStagesEditsDeletesAndTombstones(t *testing.T) {
	e := testRepo(t, "source")
	for _, p := range []string{"existing.txt", "missing.txt", "removed.txt", "staged-removal.txt", "before.jpg", ".gitignore"} {
		v := "original"
		if p == ".gitignore" {
			v = "ignored-*\n"
		}
		scheduledWrite(t, e, p, v)
	}
	retentionCommand(t, e, "repo", "commit")
	check(t, os.Remove(filepath.Join(e.root, "removed.txt")))
	retentionCommand(t, e, "repo", "commit", "--delete", "removed.txt")
	scheduledWrite(t, e, "existing.txt", "reviewed")
	scheduledWrite(t, e, "manual-stage.txt", "reviewed addition")
	check(t, gitstore.Stage(e.root, []string{"existing.txt", "manual-stage.txt"}))
	scheduledWrite(t, e, "existing.txt", "unstaged")
	scheduledWrite(t, e, "manual-stage.txt", "newer unstaged addition")
	scheduledWrite(t, e, "removed.txt", "restoration needs approval")
	scheduledWrite(t, e, "ignored-temp", "ignored")
	check(t, gitstore.Untrack(e.root, []string{"staged-removal.txt"}))
	check(t, os.Remove(filepath.Join(e.root, "missing.txt")))
	scheduledWrite(t, e, "before.jpg", "changed existing photo")
	scheduledWrite(t, e, "new.txt", "new note")
	scheduledWrite(t, e, "new.jpg", "new photo")
	check(t, e.commitAdditions(t.Context()))
	dst := scheduledHeadCopy(t, e)
	for _, p := range []string{"existing.txt", "missing.txt", "staged-removal.txt"} {
		original(t, dst, p, []byte("original"))
	}
	original(t, dst, "new.txt", []byte("new note"))
	for _, p := range []string{"new.jpg", "removed.txt", "manual-stage.txt", "ignored-temp"} {
		original(t, dst, p, nil)
	}
	blobs, err := catalog.List(dst.root)
	if err != nil || len(blobs) != 2 {
		t.Fatalf("blob records: %+v %v", blobs, err)
	}
	for _, b := range blobs {
		if b.Path == "before.jpg" && b.Size != int64(len("original")) {
			t.Fatalf("changed existing record: %+v", b)
		}
	}
	original(t, e, "removed.txt", []byte("restoration needs approval"))
	original(t, e, "existing.txt", []byte("unstaged"))
	original(t, e, "missing.txt", nil)
	check(t, gitstore.Commit(e.root, "user's staged changes"))
	user := scheduledHeadCopy(t, e)
	original(t, user, "existing.txt", []byte("reviewed"))
	original(t, user, "manual-stage.txt", []byte("reviewed addition"))
	original(t, user, "staged-removal.txt", nil)
}

func TestDeferredPeerPathWillNotBecomeAScheduledLocalAddition(t *testing.T) {
	local, remote := retentionPair(t)
	for _, p := range []string{"same.txt", "photo.jpg", "unrelated-peer.txt"} {
		scheduledWrite(t, remote, p, "remote bytes")
	}
	// Commit offline, without publishing to the local repository.
	check(t, remote.commitAdditions(t.Context()))
	for _, p := range []string{"same.txt", "photo.jpg", "local-only.txt"} {
		scheduledWrite(t, local, p, "local bytes")
	}
	head, pack := scheduledExport(t, remote)
	if err := local.integrateScheduled(t.Context(), remote.node.ID(), head, pack); !errors.Is(err, gitstore.ErrNeedsReview) {
		t.Fatalf("want review for conflicting logical paths, got %v", err)
	}
	original(t, local, "unrelated-peer.txt", []byte("remote bytes"))
	original(t, local, "photo.jpg", []byte("local bytes"))
	original(t, local, "same.txt", []byte("local bytes"))
	check(t, local.commitAdditions(t.Context()))
	copy := scheduledHeadCopy(t, local)
	original(t, copy, "same.txt", nil)
	original(t, copy, "local-only.txt", []byte("local bytes"))
	got, err := catalog.List(copy.root)
	if err != nil || len(got) != 0 {
		t.Fatalf("published local CID at disputed peer name: %+v %v", got, err)
	}
	reopened := openTestRepo(t, local.root)
	defer reopened.Close()
	scheduledWrite(t, reopened, "after-restart.txt", "next cycle")
	check(t, reopened.commitAdditions(t.Context()))
	idx, err := gitstore.Tracked(local.root)
	if err != nil || slices.Contains(idx, "same.txt") {
		t.Fatalf("disputed path staged after restart: %v %v", idx, err)
	}
	copy = scheduledHeadCopy(t, local)
	original(t, copy, "after-restart.txt", []byte("next cycle"))
	got, err = catalog.List(copy.root)
	if err != nil || len(got) != 0 {
		t.Fatalf("disputed image after reopen: %+v %v", got, err)
	}
}

func TestScheduledRoutingRoundTripKeepsExistingPayload(t *testing.T) {
	source, receiver := testRepo(t, "source"), testRepo(t, "receiver")
	sync := func() {
		t.Helper()
		tip, pack := scheduledExport(t, source)
		check(t, receiver.integrateScheduled(t.Context(), source.node.ID(), tip, pack))
	}
	const p = "notes/note.md"
	for _, e := range []*Engine{source, receiver} {
		scheduledWrite(t, e, p, "unchanged")
	}
	originalFile, err := os.Stat(filepath.Join(receiver.root, p))
	check(t, err)
	testCommand(t, t.Context(), source, "repo", "rules", "--mime", "*/*")
	testCommand(t, t.Context(), source, "repo", "commit")
	sync()
	testCommand(t, t.Context(), receiver, "repo", "commit")
	if !strings.Contains(testCommand(t, t.Context(), receiver, "blob", "list", "--tag", "all"), p) {
		t.Fatal("receiver converted a blob during ordinary commit")
	}
	testCommand(t, t.Context(), source, "mime", "defaults")
	testCommand(t, t.Context(), source, "repo", "commit")
	sync()
	if strings.Contains(testCommand(t, t.Context(), receiver, "blob", "list", "--tag", "all"), p) {
		t.Fatal("old pointer survived")
	}
	now, err := os.Stat(filepath.Join(receiver.root, p))
	if err != nil || !os.SameFile(originalFile, now) {
		t.Fatalf("rewrote inline Git copy: %v", err)
	}
	testCommand(t, t.Context(), source, "repo", "rules", "--mime", "*/*")
	testCommand(t, t.Context(), source, "repo", "commit")
	sync()
	original(t, receiver, p, []byte("unchanged"))
	if !strings.Contains(testCommand(t, t.Context(), receiver, "blob", "list", "--tag", "all"), p) {
		t.Fatal("missing pointer")
	}
	now, err = os.Stat(filepath.Join(receiver.root, p))
	if err != nil || !os.SameFile(originalFile, now) {
		t.Fatalf("rewrote blob payload: %v", err)
	}
}
