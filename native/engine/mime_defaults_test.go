package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestMIMEDefaultsRestoresOnlySavedTypes(t *testing.T) {
	e := testRepo(t, "existing")
	ctx := t.Context()
	testCommand(t, ctx, e, "repo", "rules", "--mime", "*/*", "--min-bytes", "777", "--original-ttl", "3d")
	before := e.view().Rules
	if _, err := e.Do(ctx, "mime", "defaults", "image/jpeg"); err == nil {
		t.Fatal("accepted arguments")
	}
	if e.view().Rules != before {
		t.Fatal("failed command changed rules")
	}
	testCommand(t, ctx, e, "mime", "defaults")
	want := before
	want.MIME = catalog.DefaultRules().MIME
	reopened := openTestRepo(t, e.root)
	defer reopened.Close()
	if got := reopened.view().Rules; got != want {
		t.Fatalf("saved rules %+v, want %+v", got, want)
	}
}

func TestSourceCommitReclassifiesMaterializedTextAfterDefaults(t *testing.T) {
	e := testRepo(t, "existing")
	testCommand(t, t.Context(), e, "repo", "rules", "--mime", "*/*")
	const name = "note.txt"
	scheduledWrite(t, e, name, "existing worktree bytes")
	testCommand(t, t.Context(), e, "repo", "commit")
	if got := testCommand(t, t.Context(), e, "blob", "list", "--tag", "all"); !strings.Contains(got, name) {
		t.Fatalf("wildcard repo missing managed file: %s", got)
	}
	testCommand(t, t.Context(), e, "mime", "defaults")
	if got := testCommand(t, t.Context(), e, "blob", "list", "--tag", "all"); !strings.Contains(got, name) {
		t.Fatalf("rule edit rewrote the committed file: %s", got)
	}
	if got := testCommand(t, t.Context(), e, "repo", "review"); !strings.Contains(got, name) {
		t.Fatalf("missing source conversion in review: %s", got)
	}
	testCommand(t, t.Context(), e, "repo", "commit")
	if got := testCommand(t, t.Context(), e, "blob", "list", "--tag", "all"); strings.Contains(got, name) {
		t.Fatalf("file still has a blob pointer: %s", got)
	}
	tracked, err := gitstore.Tracked(e.root)
	if err != nil || !slices.Contains(tracked, name) {
		t.Fatalf("text file missing from Git index: %v (%v)", tracked, err)
	}
}
