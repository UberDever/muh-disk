package catalog

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestReviewedCommitSkipsCleanGitFilesAndFindsLaterEdit(t *testing.T) {
	root, node := setup(t)
	ctx := t.Context()
	writeText(t, root, "same.txt", "stay")
	writeText(t, root, "edited.txt", "base")
	writeText(t, root, "staged.txt", "old")
	// Ensure the initial index write follows the files' timestamp tick.
	time.Sleep(10 * time.Millisecond)
	rules := DefaultRules()
	stage := func() []string {
		t.Helper()
		var visited []string
		err := StageReviewed(ctx, root, node, nil, nil, rules, func(i, total int, p string) { visited = append(visited, p) }, nil)
		check(t, err)
		return visited
	}
	if got := stage(); len(got) != 3 {
		t.Fatal(got)
	}
	check(t, gitstore.Commit(root, "initial"))
	got, err := Changes(ctx, root, rules)
	if err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}

	writeText(t, root, "staged.txt", "user stage")
	time.Sleep(10 * time.Millisecond)
	check(t, gitstore.Stage(root, []string{"staged.txt"}))
	indexPath := filepath.Join(root, ".git", "index")
	beforeIndex, err := os.Stat(indexPath)
	check(t, err)
	if got := stage(); len(got) != 0 {
		t.Fatalf("clean Git files were visited: %v", got)
	}

	afterIndex, err := os.Stat(indexPath)
	if err != nil || !os.SameFile(beforeIndex, afterIndex) || !beforeIndex.ModTime().Equal(afterIndex.ModTime()) {
		t.Fatal("no-op staging rewrote index", err)
	}

	edited := filepath.Join(root, "edited.txt")
	old, err := os.Stat(edited)
	check(t, err)
	writeText(t, root, "edited.txt", "edit")
	check(t, os.Chtimes(edited, old.ModTime(), old.ModTime()))
	got, err = Changes(ctx, root, rules)
	if err != nil || !slices.Contains(got, "modified\tedited.txt") || !slices.Contains(got, "modified\tstaged.txt") {
		t.Fatal(got, err)
	}
	if got := stage(); !slices.Equal(got, []string{"edited.txt"}) {
		t.Fatalf("staging candidates: %v", got)
	}
	check(t, gitstore.Commit(root, "later edit"))
	var pack bytes.Buffer
	check(t, gitstore.Export(root, &pack))
	peer, _ := setup(t)
	head, err := gitstore.Head(root)
	check(t, err)
	check(t, gitstore.Integrate(peer, "sender", head, &pack))
	for p, want := range map[string]string{"same.txt": "stay", "edited.txt": "edit", "staged.txt": "user stage"} {
		got, err := os.ReadFile(filepath.Join(peer, p))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, want %q (%v)", p, got, want, err)
		}
	}
}
