package gitstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func repo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	check(t, Init(root))
	return root
}
func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func write(t *testing.T, root, path, value string) {
	t.Helper()
	filename := filepath.Join(root, path)
	check(t, os.MkdirAll(filepath.Dir(filename), 0755))
	check(t, os.WriteFile(filename, []byte(value), 0644))
}
func read(t *testing.T, root, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, path))
	check(t, err)
	return string(data)
}
func snapshot(t *testing.T, root, path, value string) {
	t.Helper()
	write(t, root, path, value)
	check(t, Stage(root, []string{path}))
	check(t, Commit(root, "snapshot"))
}
func transfer(t *testing.T, from, to string) error {
	t.Helper()
	var buf bytes.Buffer
	check(t, Export(from, &buf))
	head, err := Head(from)
	check(t, err)
	return Integrate(to, "peer", head, &buf)
}

func TestIndependentHistoriesAndDirtyWorktree(t *testing.T) {
	phone, laptop := repo(t), repo(t)
	snapshot(t, phone, "notes", "one")
	snapshot(t, laptop, "drawing", "two")
	check(t, transfer(t, phone, laptop))
	check(t, transfer(t, laptop, phone))
	if read(t, phone, "drawing") != "two" || read(t, laptop, "notes") != "one" {
		t.Fatal("missing merged file")
	}
	write(t, laptop, "draft", "reviewed")
	check(t, Stage(laptop, []string{"draft"}))
	write(t, laptop, "draft", "later")
	snapshot(t, phone, "remote", "remote edit")
	check(t, transfer(t, phone, laptop))
	check(t, Commit(laptop, "queued"))
	check(t, transfer(t, laptop, phone))
	if read(t, phone, "draft") != "reviewed" || read(t, laptop, "draft") != "later" {
		t.Fatal("lost reviewed or unstaged bytes")
	}
}

func TestResolveAndRetainNonConflictingFiles(t *testing.T) {
	a, b := repo(t), repo(t)
	snapshot(t, a, "photo.txt", "base")
	check(t, transfer(t, a, b))
	snapshot(t, a, "photo.txt", "incoming")
	snapshot(t, a, "incoming.txt", "untouched")
	snapshot(t, b, "photo.txt", "local")
	orig, _ := Head(b)
	if err := transfer(t, a, b); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	now, _ := Head(b)
	if now != orig || read(t, b, "photo.txt") != "local" {
		t.Fatal("conflict changed local checkout")
	}
	check(t, Resolve(b, "peer", "local"))
	if read(t, b, "photo.txt") != "local" || read(t, b, "incoming.txt") != "untouched" {
		t.Fatal("resolution discarded clean changes")
	}
	check(t, transfer(t, b, a))
}

func TestProtectionAndPackVerification(t *testing.T) {
	a, b := repo(t), repo(t)
	snapshot(t, a, ".gitignore", "*.png\n")
	check(t, transfer(t, a, b))
	snapshot(t, a, "image.png", "incoming")
	write(t, b, "image.png", "untracked and ignored")
	if err := transfer(t, a, b); err == nil {
		t.Fatal("overwrote ignored file")
	}
	if read(t, b, "image.png") != "untracked and ignored" {
		t.Fatal("lost ignored file")
	}
	var buf bytes.Buffer
	check(t, Export(a, &buf))
	head, _ := Head(a)
	old, _ := Head(b)
	if err := Integrate(b, "peer", head, bytes.NewReader(buf.Bytes()[:buf.Len()/2])); err == nil {
		t.Fatal("accepted incomplete pack")
	}
	now, _ := Head(b)
	if old != now {
		t.Fatal("incomplete pack advanced HEAD")
	}
}

func TestReceiptAndUnbornStaging(t *testing.T) {
	a, b := repo(t), repo(t)
	snapshot(t, a, "network.txt", "downloaded")
	write(t, b, "pending", "reviewed")
	check(t, Stage(b, []string{"pending"}))
	write(t, b, "pending", "unstaged")
	check(t, transfer(t, a, b))
	p := ".muh-disk/receipts/pixel"
	write(t, b, p, "a(v[1B]2[1B]p[1B]x[1B]c[1B]1)")
	check(t, CommitOnly(b, "received", []string{p}))
	f, err := FilesAtHead(b, ".muh-disk/receipts")
	check(t, err)
	if string(f["pixel"]) != "a(v[1B]2[1B]p[1B]x[1B]c[1B]1)" {
		t.Fatal("receipt missing")
	}
	check(t, transfer(t, b, a))
	if _, err := os.Stat(filepath.Join(a, "pending")); !os.IsNotExist(err) {
		t.Fatal("receipt published pending user edits")
	}
	check(t, Commit(b, "reviewed"))
	check(t, transfer(t, b, a))
	if read(t, b, "pending") != "unstaged" || read(t, a, "pending") != "reviewed" {
		t.Fatal("receipt lost queued or unstaged changes")
	}
}

func TestGuardPaths(t *testing.T) {
	a := repo(t)
	for _, p := range []string{"../outside", ".git/config", ".GIT/refs", ".muh-disk/private/config", "foo\\bar"} {
		if err := Stage(a, []string{p}); err == nil {
			t.Fatalf("accepted %q", p)
		}
	}
	check(t, os.Symlink(t.TempDir(), filepath.Join(a, "linked")))
	if err := Stage(a, []string{"linked/file"}); err == nil {
		t.Fatal("followed symlink")
	}
}

func TestIncomingChangesLeaveConflictingStagedSnapshotIntact(t *testing.T) {
	a, b := repo(t), repo(t)
	snapshot(t, a, "tracked", "base")
	check(t, transfer(t, a, b))
	write(t, b, "tracked", "reviewed")
	check(t, Stage(b, []string{"tracked"}))
	write(t, b, "tracked", "base")
	old, err := Head(b)
	check(t, err)
	snapshot(t, a, "tracked", "remote")
	if err := transfer(t, a, b); err == nil {
		t.Fatal("incoming change replaced staged version")
	}
	now, err := Head(b)
	check(t, err)
	if old != now || read(t, b, "tracked") != "base" {
		t.Fatal("conflict changed checkout")
	}
	check(t, Commit(b, "save work"))
	fresh := repo(t)
	check(t, transfer(t, b, fresh))
	if read(t, fresh, "tracked") != "reviewed" {
		t.Fatal("lost reviewed staged bytes")
	}
}

func TestResolveStagedOverlapOnly(t *testing.T) {
	for _, choice := range []string{"local", "peer"} {
		t.Run(choice, func(t *testing.T) {
			a, b := repo(t), repo(t)
			snapshot(t, a, "tracked", "base")
			check(t, transfer(t, a, b))
			write(t, b, "draft", "private")
			write(t, b, "tracked", "reviewed")
			check(t, Stage(b, []string{"draft", "tracked"}))
			snapshot(t, a, "tracked", "incoming")
			if err := transfer(t, a, b); !errors.Is(err, ErrConflict) {
				t.Fatalf("expected conflict, got %v", err)
			}
			check(t, Resolve(b, "peer", choice))
			fresh := repo(t)
			check(t, transfer(t, b, fresh))
			want := "reviewed"
			if choice == "peer" {
				want = "incoming"
			}
			if read(t, fresh, "tracked") != want || read(t, b, "tracked") != want {
				t.Fatal("wrong resolution")
			}
			if _, err := os.Stat(filepath.Join(fresh, "draft")); !os.IsNotExist(err) {
				t.Fatal("published unrelated pending file")
			}
			check(t, Commit(b, "explicit commit"))
			check(t, transfer(t, b, fresh))
			if read(t, fresh, "draft") != "private" {
				t.Fatal("lost unrelated pending file")
			}
		})
	}
}

func TestResetToFetchedPeer(t *testing.T) {
	remote, local := repo(t), repo(t)
	snapshot(t, remote, "tracked", "peer")
	check(t, transfer(t, remote, local))
	snapshot(t, local, "tracked", "local")
	before, _ := Head(local)
	write(t, local, "photo.png", "media")
	write(t, local, "tracked", "unsaved")
	if err := ResetToPeer(local, "peer"); err == nil {
		t.Fatal("reset dirty worktree")
	}
	if read(t, local, "tracked") != "unsaved" {
		t.Fatal("lost dirty file")
	}
	write(t, local, "tracked", "local")
	check(t, ResetToPeer(local, "peer"))
	if read(t, local, "tracked") != "peer" || read(t, local, "photo.png") != "media" {
		t.Fatal("unexpected reset worktree")
	}
	recovery := read(t, local, ".git/refs/muh-disk/recovery/"+before)
	if recovery != before+"\n" {
		t.Fatal("old branch tip not retained")
	}
}

func TestRebaseOnFetchedPeer(t *testing.T) {
	remote, local := repo(t), repo(t)
	snapshot(t, remote, "base", "base")
	check(t, transfer(t, remote, local))
	snapshot(t, local, "local", "one")
	snapshot(t, local, "local", "two")
	snapshot(t, remote, "network", "new")
	// Fetch imports all objects even if an untracked collision blocks checkout.
	write(t, local, "network", "unsaved")
	if err := transfer(t, remote, local); err == nil {
		t.Fatal("expected collision")
	}
	if err := RebaseOntoPeer(local, "peer"); err == nil {
		t.Fatal("rebase overwrote untracked file")
	}
	if read(t, local, "network") != "unsaved" {
		t.Fatal("lost untracked file")
	}
	check(t, os.Remove(filepath.Join(local, "network")))
	before, _ := Head(local)
	check(t, RebaseOntoPeer(local, "peer"))
	after, _ := Head(local)
	if after == before || read(t, local, "local") != "two" || read(t, local, "network") != "new" {
		t.Fatal("incorrect rebased result")
	}
	if read(t, local, ".git/refs/muh-disk/recovery/"+before) != before+"\n" {
		t.Fatal("missing recovery ref")
	}
	check(t, transfer(t, local, remote))
	remoteHead, _ := Head(remote)
	if remoteHead != after {
		t.Fatal("rebased branch did not fast-forward upstream")
	}
}

func TestRebaseConflictLeavesOriginalTree(t *testing.T) {
	remote, local := repo(t), repo(t)
	snapshot(t, remote, "shared", "base")
	check(t, transfer(t, remote, local))
	snapshot(t, local, "early", "local")
	snapshot(t, local, "shared", "conflict")
	snapshot(t, remote, "shared", "remote")
	if err := transfer(t, remote, local); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected merge conflict; got %v", err)
	}
	before, _ := Head(local)
	if err := RebaseOntoPeer(local, "peer"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected replay conflict; got %v", err)
	}
	after, _ := Head(local)
	if after != before || read(t, local, "early") != "local" || read(t, local, "shared") != "conflict" {
		t.Fatal("partial rebase escaped")
	}
	check(t, ResetToPeer(local, "peer")) // also checks that the index remained clean
	if _, err := os.Stat(filepath.Join(local, "early")); !os.IsNotExist(err) {
		t.Fatal("reset retained old tracked file")
	}
}
