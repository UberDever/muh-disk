package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestMIMEDefaultsRestoresOnlySavedTypes(t *testing.T) {
	e := testRepo(t, "existing")
	ctx := t.Context()
	if _, err := e.Do(ctx, "repo", "rules", "--mime", "*/*", "--min-bytes", "777", "--original-ttl", "3d"); err != nil {
		t.Fatal(err)
	}
	before := e.view().Rules
	if _, err := e.Do(ctx, "mime", "defaults", "image/jpeg"); err == nil {
		t.Fatal("accepted arguments")
	}
	if e.view().Rules != before {
		t.Fatal("failed command changed rules")
	}
	if _, err := e.Do(ctx, "mime", "defaults"); err != nil {
		t.Fatal(err)
	}
	want := before
	want.MIME = catalog.DefaultRules().MIME
	reopened, err := Open(e.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.view().Rules; got != want {
		t.Fatalf("saved rules %+v, want %+v", got, want)
	}
}

func TestSourceCommitReclassifiesMaterializedTextAfterDefaults(t *testing.T) {
	e := testRepo(t, "existing")
	run := func(args ...string) string {
		t.Helper()
		out, err := e.Do(t.Context(), args...)
		if err != nil {
			t.Fatalf("%v: %s (%v)", args, out, err)
		}
		return out
	}
	run("repo", "rules", "--mime", "*/*")
	const name = "note.txt"
	if err := os.WriteFile(filepath.Join(e.root, name), []byte("existing worktree bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	run("repo", "commit")
	if got := run("blob", "list", "--tag", "all"); !strings.Contains(got, name) {
		t.Fatalf("wildcard repo missing managed file: %s", got)
	}
	run("mime", "defaults")
	if got := run("blob", "list", "--tag", "all"); !strings.Contains(got, name) {
		t.Fatalf("rule edit rewrote the committed file: %s", got)
	}
	if got := run("repo", "review"); !strings.Contains(got, name) {
		t.Fatalf("missing source conversion in review: %s", got)
	}
	run("repo", "commit")
	if got := run("blob", "list", "--tag", "all"); strings.Contains(got, name) {
		t.Fatalf("file still has a blob pointer: %s", got)
	}
	tracked, err := gitstore.Tracked(e.root)
	if err != nil || !slices.Contains(tracked, name) {
		t.Fatalf("text file missing from Git index: %v (%v)", tracked, err)
	}
}
