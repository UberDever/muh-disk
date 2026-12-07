package disk

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sandbox(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("HOME", d)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(d, "config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return d
}
func setupTest(t *testing.T, dir string) *Repo {
	t.Helper()
	r, e := Setup(dir, Defaults())
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func put(t *testing.T, dir, p, s string) {
	t.Helper()
	full := filepath.Join(dir, p)
	if e := os.MkdirAll(filepath.Dir(full), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(full, []byte(s), 0644); e != nil {
		t.Fatal(e)
	}
}
func get(t *testing.T, dir, p string) string {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(dir, p))
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}
func gitTest(t *testing.T, r *Repo, args ...string) string {
	t.Helper()
	out, e := r.value(args...)
	if e != nil {
		t.Fatal(e)
	}
	return out
}
func TestPhoneToSleepingTablet(t *testing.T) {
	base := sandbox(t)
	a := setupTest(t, filepath.Join(base, "phone"))
	path := filepath.Join(base, "tablet")
	if e := a.Peer("tablet", path); e != nil {
		t.Fatal(e)
	}
	photo := "Pictures/summer party.jpg"
	content := strings.Repeat("photo bytes", 300)
	put(t, a.Root, photo, content)
	put(t, a.Root, "notes/day.txt", "test note")
	report, e := a.Commit(nil, nil)
	if e != nil || !strings.Contains(report, "waiting") {
		t.Fatalf("offline commit: %s %v", report, e)
	}
	if _, e = a.git("cat-file", "-e", "HEAD:"+photo); e == nil {
		t.Fatal("photo bytes entered Git worktree tree")
	}
	if _, e = a.Payload(photo); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(filepath.Join(a.Root, photo)); e != nil {
		t.Fatal(e)
	}
	b := setupTest(t, path)
	if e = b.Peer("phone", a.Root); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Sync(); e != nil {
		t.Fatal(e)
	}
	if got := get(t, b.Root, "notes/day.txt"); got != "test note" {
		t.Fatal(got)
	}
	if _, e = os.Stat(filepath.Join(b.Root, photo)); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("sync unexpectedly delivered photo: %v", e)
	}
	list, e := b.Changes(false)
	if e != nil || len(list) != 1 || list[0] != (Change{"missing", photo}) {
		t.Fatalf("changes: %+v %v", list, e)
	}
	if _, e = b.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Payload(photo); e != nil {
		t.Fatal("unconfirmed absence deleted metadata", e)
	}
	if e = a.Work(); e != nil {
		t.Fatal(e)
	}
	if got := get(t, b.Root, photo); got != content {
		t.Fatal("staged transfer mismatch")
	}
	// Explicit deletion propagates the metadata. The other device's retained
	// bytes need an explicit restore, even when it commits a different file.
	if _, e = a.Commit([]string{photo}, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Payload(photo); e == nil {
		t.Fatal("peer still knows pointer")
	}
	if get(t, b.Root, photo) != content {
		t.Fatal("retained bytes lost")
	}
	list, e = b.Changes(false)
	if e != nil || len(list) != 1 || list[0] != (Change{"restore", photo}) {
		t.Fatalf("re-add list: %+v %v", list, e)
	}
	put(t, b.Root, "new.txt", "another")
	if _, e = b.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Payload(photo); e == nil {
		t.Fatal("resurrected file without consent")
	}
	if _, e = b.Commit(nil, []string{photo}); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Payload(photo); e != nil {
		t.Fatal(e)
	}
}
func TestDivergenceAndManualRecovery(t *testing.T) {
	base := sandbox(t)
	a := setupTest(t, filepath.Join(base, "a"))
	b := setupTest(t, filepath.Join(base, "b"))
	put(t, a.Root, "note.txt", "base")
	if _, e := a.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if e := b.Peer("a", a.Root); e != nil {
		t.Fatal(e)
	}
	if _, e := b.Sync(); e != nil {
		t.Fatal(e)
	}
	if e := b.Peer("a", filepath.Join(base, "offline")); e != nil {
		t.Fatal(e)
	}
	put(t, a.Root, "note.txt", "A")
	put(t, b.Root, "note.txt", "B")
	if _, e := a.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if _, e := b.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if e := b.Peer("a", a.Root); e != nil {
		t.Fatal(e)
	}
	if _, e := b.Sync(); e == nil {
		t.Fatal("expected conflict")
	}
	st, e := b.Status()
	if e != nil || !strings.Contains(st, "note.txt") {
		t.Fatalf("conflict status %s %v", st, e)
	}
	put(t, b.Root, "note.txt", "resolved")
	gitTest(t, b, "add", "--", "note.txt")
	gitTest(t, b, "commit", "-m", "resolve note")
	if _, e := b.Sync(); e != nil {
		t.Fatal(e)
	}
	if get(t, a.Root, "note.txt") != "resolved" {
		t.Fatal("resolution not published")
	}
}
func TestNoImplicitInlineRemovalOrStagedChange(t *testing.T) {
	r := setupTest(t, filepath.Join(sandbox(t), "repo"))
	p := "leading - and\nnewline.md"
	put(t, r.Root, p, "first")
	if _, e := r.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if e := os.Remove(filepath.Join(r.Root, p)); e != nil {
		t.Fatal(e)
	}
	if _, e := r.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if gitTest(t, r, "show", "HEAD:"+p) != "first" {
		t.Fatal("deleted implicitly")
	}
	if _, e := r.Commit([]string{p}, nil); e != nil {
		t.Fatal(e)
	}
	put(t, r.Root, p, "restore")
	if _, e := r.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if _, e := r.git("show", "HEAD:"+p); e == nil {
		t.Fatal("re-added implicitly")
	}
	if _, e := r.Commit(nil, []string{p}); e != nil {
		t.Fatal(e)
	}
	put(t, r.Root, "hand.txt", "staged")
	gitTest(t, r, "add", "hand.txt")
	if _, e := r.Commit(nil, nil); e == nil {
		t.Fatal("committed unrelated staged Git work")
	}
	if gitTest(t, r, "diff", "--cached", "--name-only") != "hand.txt" {
		t.Fatal("clobbered Git index")
	}
}
func TestSeparateGitDirAndShallowEnrollment(t *testing.T) {
	base := sandbox(t)
	o := Defaults()
	o.GitDir = filepath.Join(base, "private-git")
	a, e := Setup(filepath.Join(base, "source"), o)
	if e != nil {
		t.Fatal(e)
	}
	for _, s := range []string{"1", "2", "3"} {
		put(t, a.Root, "n.txt", s)
		if _, e = a.Commit(nil, nil); e != nil {
			t.Fatal(e)
		}
	}
	o = Defaults()
	o.History = "none"
	b, e := Setup(filepath.Join(base, "b"), o)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.Peer("source", a.Root); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Sync(); e != nil {
		t.Fatal(e)
	}
	if got := gitTest(t, b, "rev-list", "--count", "HEAD"); got != "1" {
		t.Fatal("history", got)
	}
	o.History = "full"
	b, e = Setup(b.Root, o)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.Sync(); e != nil {
		t.Fatal(e)
	}
	if gitTest(t, b, "rev-list", "--count", "HEAD") != "3" {
		t.Fatal("did not recover full history")
	}
}

func TestCommitBetweenPointerUpdateAndDelivery(t *testing.T) {
	base := sandbox(t)
	a := setupTest(t, filepath.Join(base, "a"))
	b := setupTest(t, filepath.Join(base, "b"))
	if e := a.Peer("b", b.Root); e != nil {
		t.Fatal(e)
	}
	put(t, a.Root, "photo.jpg", "first")
	if _, e := a.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if e := a.Work(); e != nil {
		t.Fatal(e)
	}
	put(t, a.Root, "photo.jpg", "second")
	if _, e := a.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	expected, e := a.Payload("photo.jpg")
	if e != nil {
		t.Fatal(e)
	}
	put(t, b.Root, "unrelated.txt", "note")
	if _, e = b.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if got, e := b.Payload("photo.jpg"); e != nil || got != expected {
		t.Fatalf("rolled back incoming pointer: %v %v", got, e)
	}
	if e = a.Work(); e != nil {
		t.Fatal(e)
	}
	if get(t, b.Root, "photo.jpg") != "second" {
		t.Fatal("updated photo not delivered")
	}
}
func TestShallowSnapshotPreservesConfirmedDeletion(t *testing.T) {
	base := sandbox(t)
	a := setupTest(t, filepath.Join(base, "a"))
	put(t, a.Root, "old.jpg", "old")
	if _, e := a.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if e := os.Remove(filepath.Join(a.Root, "old.jpg")); e != nil {
		t.Fatal(e)
	}
	if _, e := a.Commit([]string{"old.jpg"}, nil); e != nil {
		t.Fatal(e)
	}
	opts := Defaults()
	opts.History = "none"
	b, e := Setup(filepath.Join(base, "b"), opts)
	if e != nil {
		t.Fatal(e)
	}
	put(t, b.Root, "old.jpg", "old")
	if e = b.Peer("a", a.Root); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Sync(); e != nil {
		t.Fatal(e)
	}
	list, e := b.Changes(false)
	if e != nil || len(list) != 1 || list[0] != (Change{"restore", "old.jpg"}) {
		t.Fatalf("lost deletion at the shallow boundary: %v %v", list, e)
	}
	if _, e = b.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Payload("old.jpg"); e == nil {
		t.Fatal("restored implicitly")
	}
}

func TestIgnoredLocalFileBlocksSync(t *testing.T) {
	for _, direction := range []string{"push", "pull"} {
		for _, existing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/existing=%t", direction, existing), func(t *testing.T) {
				base := sandbox(t)
				a, b := setupTest(t, filepath.Join(base, "a")), setupTest(t, filepath.Join(base, "b"))
				if existing {
					put(t, a.Root, "shared.txt", "shared")
					gitTest(t, a, "add", "shared.txt")
					gitTest(t, a, "commit", "-m", "shared")
					gitTest(t, b, "fetch", a.Root, a.Branch)
					gitTest(t, b, "merge", "--ff-only", "FETCH_HEAD")
				}
				put(t, a.Root, "private.txt", "incoming")
				gitTest(t, a, "add", "private.txt")
				gitTest(t, a, "commit", "-m", "incoming")
				put(t, b.Root, ".git/info/exclude", "private.txt\n")
				put(t, b.Root, "private.txt", "local")
				sender, peer := a, b
				if direction == "pull" {
					sender, peer = b, a
				}
				if err := sender.Peer("peer", peer.Root); err != nil {
					t.Fatal(err)
				}
				if _, err := sender.Sync(); err == nil || !strings.Contains(err.Error(), "private.txt") {
					t.Fatalf("expected collision, got %v", err)
				}
				if got := get(t, b.Root, "private.txt"); got != "local" {
					t.Fatalf("lost local bytes: %q", got)
				}
				if b.hasHead() != existing {
					t.Fatal("receiver HEAD changed")
				}
				if _, e := b.git("ls-files", "--error-unmatch", "private.txt"); e == nil {
					t.Fatal("receiver index changed")
				}
			})
		}
	}
}

func TestTrackedFileVanishesDuringAdd(t *testing.T) {
	base := sandbox(t)
	r := setupTest(t, filepath.Join(base, "repo"))
	put(t, r.Root, "file.txt", "before")
	gitTest(t, r, "add", "file.txt")
	gitTest(t, r, "commit", "-m", "tracked")
	head := gitTest(t, r, "rev-parse", "HEAD")
	index := get(t, r.Root, ".git/index")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", git)
	t.Setenv("RACE_FILE", filepath.Join(r.Root, "file.txt"))
	put(t, base, "bin/git", `#!/bin/sh
for arg do
    if [ "$arg" = "--pathspec-file-nul" ]; then
        rm -- "$RACE_FILE" || exit 1
        break
    fi
done
exec "$REAL_GIT" "$@"
`)
	if err := os.Chmod(filepath.Join(base, "bin/git"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(base, "bin")+":"+os.Getenv("PATH"))
	if _, err = r.Commit(nil, nil); err == nil || !strings.Contains(err.Error(), "during staging") {
		t.Fatalf("expected aborted staging, got %v", err)
	}
	if get(t, r.Root, ".git/index") != index || gitTest(t, r, "rev-parse", "HEAD") != head {
		t.Fatal("failed commit changed index or HEAD")
	}
}

func TestPublishOfflineStorageRuleChange(t *testing.T) {
	base := sandbox(t)
	a := setupTest(t, filepath.Join(base, "a"))
	b := setupTest(t, filepath.Join(base, "b"))
	opts := a.Options
	opts.MIME = ""
	var e error
	a, e = Setup(a.Root, opts)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Peer("b", b.Root); e != nil {
		t.Fatal(e)
	}
	put(t, a.Root, "photo.jpg", "previously inline")
	if _, e = a.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if e = a.Peer("b", filepath.Join(base, "asleep")); e != nil {
		t.Fatal(e)
	}
	opts.MIME = "image/*"
	a, e = Setup(a.Root, opts)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = a.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	if e = a.Peer("b", b.Root); e != nil {
		t.Fatal(e)
	}
	if _, e = a.Sync(); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Payload("photo.jpg"); e != nil {
		t.Fatal(e)
	}
}
