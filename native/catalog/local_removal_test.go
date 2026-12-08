package catalog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Trigger an operation after the quarantine file has been opened and the
// verifier starts reading it. Keep the ordering independent of clock speed.
type removalReadContext struct {
	context.Context
	onCheck func()
}

func (c removalReadContext) Err() error {
	c.onCheck()
	return c.Context.Err()
}

func TestRemovalRechecksAttributesAfterMove(t *testing.T) {
	root := t.TempDir()
	const name = "restored.jpg"
	writeFile(t, filepath.Join(root, name), []byte("reviewed bytes"))
	r, err := RemovalCandidate(root, name, "restored")
	check(t, err)
	r, err = PrepareLocalRemoval(t.Context(), root, r)
	check(t, err)
	moved := filepath.Join(root, removalQuarantine, name)
	refreshed := false
	ctx := removalReadContext{t.Context(), func() {
		if refreshed {
			return
		}
		if _, err := os.Lstat(moved); os.IsNotExist(err) {
			return
		}
		check(t, os.Chmod(moved, 0400))
		refreshed = true
	}}
	check(t, RemoveReviewedLocal(ctx, root, r))
	if !refreshed {
		t.Fatal("attribute refresh did not run")
	}
	for _, path := range []string{filepath.Join(root, name), moved} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed: %v", path, err)
		}
	}
}

func TestVerifyMovedRemovalRejectsEditDuringRead(t *testing.T) {
	root := t.TempDir()
	const name = "restored.jpg"
	full := filepath.Join(root, name)
	writeFile(t, full, []byte("before"))
	r, err := RemovalCandidate(root, name, "restored")
	check(t, err)
	r, err = PrepareLocalRemoval(t.Context(), root, r)
	check(t, err)
	f, err := os.Open(full)
	check(t, err)
	defer f.Close()
	st, err := f.Stat()
	check(t, err)
	changed := false
	ctx := removalReadContext{t.Context(), func() {
		if changed {
			return
		}
		check(t, os.WriteFile(full, []byte("edited"), 0600))
		check(t, os.Chtimes(full, st.ModTime(), st.ModTime()))
		changed = true
	}}
	if _, err := verifyMovedRemoval(ctx, f, r); !errors.Is(err, errRemovalChanged) {
		t.Fatalf("accepted a same-size edit with preserved mtime: %v", err)
	}
}
