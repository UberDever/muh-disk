package disk

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestSharedWorktreePath(t *testing.T) {
	for path, want := range map[string]bool{
		"/storage/emulated/0/Documents/muh-disk": true,
		"/storage/emulated/12/test-repo ":        true,
		"/storage/emulated/0":                    false,
		"/storage/emulated/0/*":                  false,
		"/storage/emulated/self/Documents":       false,
		"/storage/emulated/0/../private":         false,
		"/data/data/com.termux/files/home/repo":  false,
	} {
		if sharedWorktreePath(path) != want {
			t.Errorf("unexpected shared worktree decision for %q", path)
		}
	}
}

func TestTrustExactWorktree(t *testing.T) {
	dir := sandbox(t)
	path := filepath.Join(dir, "test-repo ")
	other := filepath.Join(dir, "test-repo")
	setupTest(t, path)
	setupTest(t, other)
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
	check := func(path string) error {
		_, err := gitCmd(path, nil, nil, "rev-parse", "--show-toplevel")
		return err
	}
	if check(path) == nil {
		t.Fatal("expected Git ownership check to fail before enrollment repair")
	}
	r := &Repo{Root: path, safeDirectory: path}
	if root, err := r.value("rev-parse", "--show-toplevel"); err != nil || root != path {
		t.Fatalf("per-command trust: %q, %v", root, err)
	}
	if err := check(path); err == nil || check(other) == nil {
		t.Fatal("standalone Git unexpectedly trusts a shared worktree")
	}
}

func TestSharedStorageLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metadata.lock")
	release, err := sharedStorageLock(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := sharedStorageLock(path, false); !errors.Is(err, syscall.EWOULDBLOCK) {
		if other != nil {
			other()
		}
		release()
		t.Fatalf("expected contention, got %v", err)
	}
	independent, err := sharedStorageLock(path+"2", false)
	if err != nil {
		release()
		t.Fatal(err)
	}
	independent()
	done := make(chan error, 1)
	go func() {
		unlock, err := sharedStorageLock(path, true)
		if err == nil {
			unlock()
		}
		done <- err
	}()
	select {
	case <-done:
		release()
		t.Fatal("second holder acquired a live lock")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("lock was not released")
	}
}
