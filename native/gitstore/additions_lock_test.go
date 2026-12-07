package gitstore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAdditionsRetainConcurrentExternalGitStages(t *testing.T) {
	root := repo(t)
	write(t, root, "app.txt", "app")
	write(t, root, "editor.txt", "external stage")
	plan, err := PlanAdditions(root, []string{"app.txt"}, nil)
	check(t, err)
	check(t, FinishAdditions(root, plan, func(Addition) (bool, error) { return true, Stage(root, []string{"editor.txt"}) }))
	peer := repo(t)
	check(t, transfer(t, root, peer))
	if read(t, peer, "app.txt") != "app" {
		t.Fatal("missing new file")
	}
	if _, err := os.Stat(filepath.Join(peer, "editor.txt")); !os.IsNotExist(err) {
		t.Fatalf("committed external stage: %v", err)
	}
	check(t, Commit(root, "external stage"))
	check(t, transfer(t, root, peer))
	if read(t, peer, "editor.txt") != "external stage" {
		t.Fatal("lost concurrent external stage")
	}
}

func TestScheduledIndexRespectsForeignLock(t *testing.T) {
	root := repo(t)
	gitdir := filepath.Join(root, ".git")
	lock := filepath.Join(gitdir, "index.lock")
	check(t, os.WriteFile(lock, []byte("existing Git lock"), 0600))
	if release, err := lockAdditionIndex(gitdir); err == nil {
		release()
		t.Fatal("took a foreign Git lock")
	}
	if read(t, gitdir, "index.lock") != "existing Git lock" {
		t.Fatal("modified a foreign Git lock")
	}
	check(t, os.Remove(lock))
	release, err := lockAdditionIndex(gitdir)
	check(t, err)
	owned := read(t, gitdir, "index.lock")
	release()
	check(t, os.WriteFile(lock, []byte(owned), 0600))
	release, err = lockAdditionIndex(gitdir)
	check(t, err)
	release()
}
