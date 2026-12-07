package catalog

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
)

func setup(t *testing.T) (string, *content.Node) {
	t.Helper()
	root := t.TempDir()
	if err := gitstore.Init(root); err != nil {
		t.Fatal(err)
	}
	n, err := content.Open(filepath.Join(root, ".git", "muh-disk", "content"))
	if err != nil {
		t.Fatal(err)
	}
	return root, n
}

func makeBlob(t *testing.T, n *content.Node, p string, data []byte) Blob {
	t.Helper()
	cid, err := n.Add(context.Background(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return Blob{p, cid, int64(len(data))}
}

func TestInstallRejectsSymlinksTraversalAndDifferentFile(t *testing.T) {
	root, n := setup(t)
	ctx := context.Background()
	b := makeBlob(t, n, "photo.jpg", []byte("pixels"))
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "photo.jpg"), []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "album")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "photo.jpg"), filepath.Join(root, "photo.jpg")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"photo.jpg", "album/photo.jpg", "../photo", ".git/config", ".MuH-DiSk/record", "/absolute"} {
		b.Path = p
		if err := VerifyAndInstall(ctx, root, b, n, nil); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
	got, err := os.ReadFile(filepath.Join(outside, "photo.jpg"))
	if err != nil || string(got) != "unrelated" {
		t.Fatalf("outside file changed: %q, %v", got, err)
	}
}

func TestTwoPublishersOnlyOneDestinationAndIdempotentRetry(t *testing.T) {
	root, n := setup(t)
	ctx := context.Background()
	a := makeBlob(t, n, "album/same", bytes.Repeat([]byte("A"), 300000))
	b := makeBlob(t, n, a.Path, bytes.Repeat([]byte("B"), 300000))
	errs := make([]error, 2)
	var group sync.WaitGroup
	for i, blob := range []Blob{a, b} {
		group.Add(1)
		go func() { defer group.Done(); errs[i] = VerifyAndInstall(ctx, root, blob, n, nil) }()
	}
	group.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("one publisher must succeed: %v", errs)
	}
	winner := a
	if errs[1] == nil {
		winner = b
	}
	// A matching destination succeeds without access to the block store, even
	// if the previous attempt stopped just before writing its receipt.
	if err := VerifyAndInstall(ctx, root, winner, nil, nil); err != nil {
		t.Fatal(err)
	}
	first, err := ACK(root, "receiver", winner)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ACK(root, "receiver", winner)
	if err != nil || first != second {
		t.Fatalf("non-idempotent ACK: %q %q %v", first, second, err)
	}
	acks, err := Receipts(root)
	if err != nil || len(acks) != 0 {
		t.Fatalf("uncommitted receipt exposed: %v %v", acks, err)
	}
	if err := gitstore.CommitOnly(root, "receipt", []string{first}); err != nil {
		t.Fatal(err)
	}
	acks, err = Receipts(root)
	if err != nil || len(acks) != 1 || acks[0].Device != "receiver" || acks[0].Blob != winner {
		t.Fatalf("receipt: %v %v", acks, err)
	}
}

func TestManualRemovalRestoreAndCommittedCatalog(t *testing.T) {
	root, n := setup(t)
	ctx := context.Background()
	p := "photo.jpg"
	small := "notes.txt"
	if err := os.WriteFile(filepath.Join(root, p), []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, small), []byte("text"), 0600); err != nil {
		t.Fatal(err)
	}
	rules := DefaultRules()
	rules.MIME = "image/*"
	save := func(del, restore []string) {
		t.Helper()
		paths, err := ScanDecisions(ctx, root, n, del, restore, rules)
		if err != nil {
			t.Fatal(err)
		}
		if err := gitstore.Stage(root, paths); err != nil {
			t.Fatal(err)
		}
		if err := gitstore.Commit(root, "catalog test"); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := ScanWithRules(ctx, root, n, nil, rules)
	if err != nil || slices.Contains(paths, p) || !slices.Contains(paths, small) {
		t.Fatalf("wrong staged paths: %v, %v", paths, err)
	}
	if got, err := List(root); err != nil || len(got) != 0 {
		t.Fatalf("uncommitted payload leaked: %v %v", got, err)
	}
	save(nil, nil)
	got, err := List(root)
	if err != nil || len(got) != 1 || got[0].Path != p {
		t.Fatalf("catalog: %v %v", got, err)
	}
	if err := os.Remove(filepath.Join(root, p)); err != nil {
		t.Fatal(err)
	}
	missing, err := Review(root)
	if err != nil || !slices.Contains(missing, p) {
		t.Fatalf("review: %q, %v", missing, err)
	}
	if _, err := ScanWithRules(ctx, root, n, nil, rules); err != nil {
		t.Fatal(err)
	}
	save([]string{p}, nil)
	got, err = List(root)
	if err != nil || len(got) != 0 {
		t.Fatalf("deleted pointer survived: %v %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(root, p), []byte("new image"), 0600); err != nil {
		t.Fatal(err)
	}
	_, restores, err := Decisions(root)
	if err != nil || !slices.Contains(restores, p) {
		t.Fatalf("restore candidates: %q %v", restores, err)
	}
	paths, err = ScanWithRules(ctx, root, n, nil, rules)
	if err != nil || slices.Contains(paths, filepath.Join(pointers, key(p))) {
		t.Fatalf("restored without approval: %q %v", paths, err)
	}
	save(nil, []string{p})
	got, err = List(root)
	if err != nil || len(got) != 1 {
		t.Fatalf("failed to restore: %v %v", got, err)
	}
}

func TestNewPeerPointerSurvivesScanningOlderLocalPhoto(t *testing.T) {
	root, n := setup(t)
	ctx := context.Background()
	local := []byte("old image")
	const p = "photo.png"
	if err := os.WriteFile(filepath.Join(root, p), local, 0600); err != nil {
		t.Fatal(err)
	}
	paths, err := Scan(ctx, root, n, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = gitstore.Stage(root, paths); err != nil {
		t.Fatal(err)
	}
	if err = gitstore.Commit(root, "initial"); err != nil {
		t.Fatal(err)
	}
	next := makeBlob(t, n, p, []byte("new"))
	raw, err := encode('b', p, next.CID, "3")
	if err != nil {
		t.Fatal(err)
	}
	ptr := filepath.Join(pointers, key(p))
	if err = putRecord(root, ptr, raw); err != nil {
		t.Fatal(err)
	}
	if err = gitstore.CommitOnly(root, "integrated peer version", []string{ptr}); err != nil {
		t.Fatal(err)
	}
	if _, err = Scan(ctx, root, n, nil); err != nil {
		t.Fatal(err)
	}
	now, err := readRecord(root, ptr)
	if err != nil || !bytes.Equal(now, raw) {
		t.Fatalf("new pointer reverted: %q, %v", now, err)
	}
	if err = os.WriteFile(filepath.Join(root, p), []byte("edited independently"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Scan(ctx, root, n, nil); err == nil {
		t.Fatal("overwrote a peer's version when the local photo also changed")
	}
}
