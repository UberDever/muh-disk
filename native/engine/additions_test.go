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
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}
func scheduledExport(t *testing.T, e *Engine) (string, *bytes.Buffer) {
	t.Helper()
	tip, err := gitstore.Head(e.root)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := gitstore.Export(e.root, &buf); err != nil {
		t.Fatal(err)
	}
	return tip, &buf
}
func scheduledHeadCopy(t *testing.T, e *Engine) *Engine {
	t.Helper()
	dst := testRepo(t, "committed")
	tip, buf := scheduledExport(t, e)
	if err := gitstore.Integrate(dst.root, e.node.ID(), tip, buf); err != nil {
		t.Fatal(err)
	}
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
	for _, p := range []string{"removed.txt"} {
		if err := os.Remove(filepath.Join(e.root, p)); err != nil {
			t.Fatal(err)
		}
	}
	retentionCommand(t, e, "repo", "commit", "--delete", "removed.txt")
	scheduledWrite(t, e, "existing.txt", "reviewed")
	scheduledWrite(t, e, "manual-stage.txt", "reviewed addition")
	if err := gitstore.Stage(e.root, []string{"existing.txt", "manual-stage.txt"}); err != nil {
		t.Fatal(err)
	}
	scheduledWrite(t, e, "existing.txt", "unstaged")
	scheduledWrite(t, e, "manual-stage.txt", "newer unstaged addition")
	scheduledWrite(t, e, "removed.txt", "restoration needs approval")
	scheduledWrite(t, e, "ignored-temp", "ignored")
	if err := gitstore.Untrack(e.root, []string{"staged-removal.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(e.root, "missing.txt")); err != nil {
		t.Fatal(err)
	}
	scheduledWrite(t, e, "before.jpg", "changed existing photo")
	scheduledWrite(t, e, "new.txt", "new note")
	scheduledWrite(t, e, "new.jpg", "new photo")
	if err := e.commitAdditions(t.Context()); err != nil {
		t.Fatal(err)
	}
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
	if err := gitstore.Commit(e.root, "user's staged changes"); err != nil {
		t.Fatal(err)
	}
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
	if err := remote.commitAdditions(t.Context()); err != nil {
		t.Fatal(err)
	}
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
	if err := local.commitAdditions(t.Context()); err != nil {
		t.Fatal(err)
	}
	copy := scheduledHeadCopy(t, local)
	original(t, copy, "same.txt", nil)
	original(t, copy, "local-only.txt", []byte("local bytes"))
	got, err := catalog.List(copy.root)
	if err != nil || len(got) != 0 {
		t.Fatalf("published local CID at disputed peer name: %+v %v", got, err)
	}
	reopened, err := Open(local.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	scheduledWrite(t, reopened, "after-restart.txt", "next cycle")
	if err := reopened.commitAdditions(t.Context()); err != nil {
		t.Fatal(err)
	}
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
	run := func(e *Engine, args ...string) string {
		t.Helper()
		out, err := e.Do(t.Context(), args...)
		if err != nil {
			t.Fatalf("%v: %s (%v)", args, out, err)
		}
		return out
	}
	sync := func() {
		t.Helper()
		tip, pack := scheduledExport(t, source)
		if err := receiver.integrateScheduled(t.Context(), source.node.ID(), tip, pack); err != nil {
			t.Fatal(err)
		}
	}
	const p = "notes/note.md"
	for _, e := range []*Engine{source, receiver} {
		scheduledWrite(t, e, p, "unchanged")
	}
	originalFile, err := os.Stat(filepath.Join(receiver.root, p))
	if err != nil {
		t.Fatal(err)
	}
	run(source, "repo", "rules", "--mime", "*/*")
	run(source, "repo", "commit")
	sync()
	run(receiver, "repo", "commit")
	if !strings.Contains(run(receiver, "blob", "list", "--tag", "all"), p) {
		t.Fatal("receiver converted a blob during ordinary commit")
	}
	run(source, "mime", "defaults")
	run(source, "repo", "commit")
	sync()
	if strings.Contains(run(receiver, "blob", "list", "--tag", "all"), p) {
		t.Fatal("old pointer survived")
	}
	now, err := os.Stat(filepath.Join(receiver.root, p))
	if err != nil || !os.SameFile(originalFile, now) {
		t.Fatalf("rewrote inline Git copy: %v", err)
	}
	run(source, "repo", "rules", "--mime", "*/*")
	run(source, "repo", "commit")
	sync()
	original(t, receiver, p, []byte("unchanged"))
	if !strings.Contains(run(receiver, "blob", "list", "--tag", "all"), p) {
		t.Fatal("missing pointer")
	}
	now, err = os.Stat(filepath.Join(receiver.root, p))
	if err != nil || !os.SameFile(originalFile, now) {
		t.Fatalf("rewrote blob payload: %v", err)
	}
}
