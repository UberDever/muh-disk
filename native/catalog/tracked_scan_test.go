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
	save := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("same.txt", "stay")
	save("edited.txt", "base")
	save("staged.txt", "old")
	// Ensure the initial index write follows the files' timestamp tick.
	time.Sleep(10 * time.Millisecond)
	rules := DefaultRules()
	stage := func() []string {
		t.Helper()
		var visited []string
		err := StageReviewed(ctx, root, node, nil, nil, rules, func(i, total int, p string) { visited = append(visited, p) }, nil)
		if err != nil {
			t.Fatal(err)
		}
		return visited
	}
	if got := stage(); len(got) != 3 {
		t.Fatal(got)
	}
	if err := gitstore.Commit(root, "initial"); err != nil {
		t.Fatal(err)
	}
	got, err := Changes(ctx, root, rules)
	if err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}

	save("staged.txt", "user stage")
	time.Sleep(10 * time.Millisecond)
	if err := gitstore.Stage(root, []string{"staged.txt"}); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(root, ".git", "index")
	beforeIndex, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := stage(); len(got) != 0 {
		t.Fatalf("clean Git files were visited: %v", got)
	}

	afterIndex, err := os.Stat(indexPath)
	if err != nil || !os.SameFile(beforeIndex, afterIndex) || !beforeIndex.ModTime().Equal(afterIndex.ModTime()) {
		t.Fatal("no-op staging rewrote index", err)
	}

	edited := filepath.Join(root, "edited.txt")
	old, err := os.Stat(edited)
	if err != nil {
		t.Fatal(err)
	}
	save("edited.txt", "edit")
	if err = os.Chtimes(edited, old.ModTime(), old.ModTime()); err != nil {
		t.Fatal(err)
	}
	got, err = Changes(ctx, root, rules)
	if err != nil || !slices.Contains(got, "modified\tedited.txt") || !slices.Contains(got, "modified\tstaged.txt") {
		t.Fatal(got, err)
	}
	if got := stage(); !slices.Equal(got, []string{"edited.txt"}) {
		t.Fatalf("staging candidates: %v", got)
	}
	if err = gitstore.Commit(root, "later edit"); err != nil {
		t.Fatal(err)
	}
	var pack bytes.Buffer
	if err = gitstore.Export(root, &pack); err != nil {
		t.Fatal(err)
	}
	peer, _ := setup(t)
	head, err := gitstore.Head(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = gitstore.Integrate(peer, "sender", head, &pack); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"same.txt": "stay", "edited.txt": "edit", "staged.txt": "user stage"} {
		got, err := os.ReadFile(filepath.Join(peer, p))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, want %q (%v)", p, got, want, err)
		}
	}
}
