package disk

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/blob"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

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
	check(t, e)
	return r
}
func repoPair(t *testing.T, base string) (*Repo, *Repo) {
	t.Helper()
	return setupTest(t, filepath.Join(base, "a")), setupTest(t, filepath.Join(base, "b"))
}
func commitTest(t *testing.T, r *Repo) {
	t.Helper()
	if _, err := r.Commit(nil, nil); err != nil {
		t.Fatal(err)
	}
}
func put(t *testing.T, dir, p, s string) {
	t.Helper()
	full := filepath.Join(dir, p)
	check(t, os.MkdirAll(filepath.Dir(full), 0755))
	check(t, os.WriteFile(full, []byte(s), 0644))
}
func get(t *testing.T, dir, p string) string {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(dir, p))
	check(t, e)
	return string(b)
}
func gitTest(t *testing.T, r *Repo, args ...string) string {
	t.Helper()
	out, e := r.value(args...)
	check(t, e)
	return out
}
func TestPhoneToSleepingTablet(t *testing.T) {
	base := sandbox(t)
	a := setupTest(t, filepath.Join(base, "phone"))
	path := filepath.Join(base, "tablet")
	check(t, a.Peer("tablet", path))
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
	check(t, os.Remove(filepath.Join(a.Root, photo)))
	b := setupTest(t, path)
	check(t, b.Peer("phone", a.Root))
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
	commitTest(t, b)
	if _, e = b.Payload(photo); e != nil {
		t.Fatal("unconfirmed absence deleted metadata", e)
	}
	check(t, a.Work())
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
	commitTest(t, b)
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
	a, b := repoPair(t, base)
	put(t, a.Root, "note.txt", "base")
	commitTest(t, a)
	check(t, b.Peer("a", a.Root))
	if _, e := b.Sync(); e != nil {
		t.Fatal(e)
	}
	check(t, b.Peer("a", filepath.Join(base, "offline")))
	put(t, a.Root, "note.txt", "A")
	put(t, b.Root, "note.txt", "B")
	commitTest(t, a)
	commitTest(t, b)
	check(t, b.Peer("a", a.Root))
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
	commitTest(t, r)
	check(t, os.Remove(filepath.Join(r.Root, p)))
	commitTest(t, r)
	if gitTest(t, r, "show", "HEAD:"+p) != "first" {
		t.Fatal("deleted implicitly")
	}
	if _, e := r.Commit([]string{p}, nil); e != nil {
		t.Fatal(e)
	}
	put(t, r.Root, p, "restore")
	commitTest(t, r)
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
	check(t, e)
	for _, s := range []string{"1", "2", "3"} {
		put(t, a.Root, "n.txt", s)
		commitTest(t, a)
	}
	o = Defaults()
	o.History = "none"
	b, e := Setup(filepath.Join(base, "b"), o)
	check(t, e)
	check(t, b.Peer("source", a.Root))
	if _, e = b.Sync(); e != nil {
		t.Fatal(e)
	}
	if got := gitTest(t, b, "rev-list", "--count", "HEAD"); got != "1" {
		t.Fatal("history", got)
	}
	o.History = "full"
	b, e = Setup(b.Root, o)
	check(t, e)
	if _, e = b.Sync(); e != nil {
		t.Fatal(e)
	}
	if gitTest(t, b, "rev-list", "--count", "HEAD") != "3" {
		t.Fatal("did not recover full history")
	}
}

func TestCommitBetweenPointerUpdateAndDelivery(t *testing.T) {
	for _, inline := range []bool{false, true} {
		t.Run(fmt.Sprintf("convert-to-inline=%t", inline), func(t *testing.T) {
			a, b := repoPair(t, sandbox(t))
			if e := a.Peer("b", b.Root); e != nil {
				t.Fatal(e)
			}
			put(t, a.Root, "photo.jpg", "first")
			commitTest(t, a)
			if e := a.Work(); e != nil {
				t.Fatal(e)
			}
			put(t, a.Root, "photo.jpg", "second")
			commitTest(t, a)
			expected, e := a.Payload("photo.jpg")
			if e != nil {
				t.Fatal(e)
			}
			if inline {
				opts := b.Options
				opts.MIME = ""
				b, e = Setup(b.Root, opts)
				if e != nil {
					t.Fatal(e)
				}
			}
			put(t, b.Root, "unrelated.txt", "note")
			commitTest(t, b)
			if got, e := b.Payload("photo.jpg"); e != nil || got != expected {
				t.Fatalf("rolled back incoming pointer: %v %v", got, e)
			}
			put(t, b.Root, "photo.jpg", "independent local edit")
			if _, err := b.Commit(nil, nil); err == nil || !strings.Contains(err.Error(), "both the local payload and Git pointer changed") {
				t.Fatalf("concurrent edit was not preserved for review: %v", err)
			}
			if got := get(t, b.Root, "photo.jpg"); got != "independent local edit" {
				t.Fatalf("local edit changed: %q", got)
			}
			put(t, b.Root, "photo.jpg", "first")
			if e = a.Work(); e != nil {
				t.Fatal(e)
			}
			if get(t, b.Root, "photo.jpg") != "second" {
				t.Fatal("updated photo not delivered")
			}
			if inline {
				commitTest(t, b)
				if got := gitTest(t, b, "show", "HEAD:photo.jpg"); got != "second" {
					t.Fatal("converted the wrong revision:", got)
				}
			}
		})
	}
}
func TestShallowSnapshotPreservesConfirmedDeletion(t *testing.T) {
	base := sandbox(t)
	a := setupTest(t, filepath.Join(base, "a"))
	put(t, a.Root, "old.jpg", "old")
	commitTest(t, a)
	check(t, os.Remove(filepath.Join(a.Root, "old.jpg")))
	if _, e := a.Commit([]string{"old.jpg"}, nil); e != nil {
		t.Fatal(e)
	}
	opts := Defaults()
	opts.History = "none"
	b, e := Setup(filepath.Join(base, "b"), opts)
	check(t, e)
	put(t, b.Root, "old.jpg", "old")
	check(t, b.Peer("a", a.Root))
	if _, e = b.Sync(); e != nil {
		t.Fatal(e)
	}
	list, e := b.Changes(false)
	if e != nil || len(list) != 1 || list[0] != (Change{"restore", "old.jpg"}) {
		t.Fatalf("lost deletion at the shallow boundary: %v %v", list, e)
	}
	commitTest(t, b)
	if _, e = b.Payload("old.jpg"); e == nil {
		t.Fatal("restored implicitly")
	}
}

func TestIgnoredLocalFileBlocksSync(t *testing.T) {
	for _, direction := range []string{"push", "pull"} {
		for _, existing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/existing=%t", direction, existing), func(t *testing.T) {
				base := sandbox(t)
				a, b := repoPair(t, base)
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
				check(t, sender.Peer("peer", peer.Root))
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

func interceptGit(t *testing.T, script string) {
	t.Helper()
	git, err := exec.LookPath("git")
	check(t, err)
	dir := t.TempDir()
	t.Setenv("REAL_GIT", git)
	put(t, dir, "git", "#!/bin/sh\n"+script+"\nexec \"$REAL_GIT\" \"$@\"\n")
	check(t, os.Chmod(filepath.Join(dir, "git"), 0755))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestIncomingHeadDuringCommit(t *testing.T) {
	r := setupTest(t, filepath.Join(sandbox(t), "repo"))
	const path = "photo.jpg"
	put(t, r.Root, path, "old revision")
	commitTest(t, r)
	gitTest(t, r, "checkout", "-b", "incoming")
	incoming, err := blob.Pointer(strings.NewReader("new revision"))
	check(t, err)
	put(t, r.Root, pointerDir+path, incoming)
	gitTest(t, r, "commit", "-am", "new pointer")
	expectedHead := gitTest(t, r, "rev-parse", "HEAD")
	gitTest(t, r, "checkout", r.Branch)
	t.Setenv("REVIEW_REPO", r.Root)
	interceptGit(t, `case "$*" in
    *"ls-tree -r -z --name-only "*) "$REAL_GIT" -C "$REVIEW_REPO" merge --ff-only incoming >/dev/null || exit 1 ;;
esac`)
	if _, err := r.Commit(nil, nil); err == nil || !strings.Contains(err.Error(), "HEAD changed") {
		t.Fatalf("expected a safe retry after a concurrent fast-forward, got %v", err)
	}
	if gitTest(t, r, "rev-parse", "HEAD") != expectedHead || get(t, r.Root, pointerDir+path) != incoming {
		t.Fatal("commit replaced the incoming revision")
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
	t.Setenv("RACE_FILE", filepath.Join(r.Root, "file.txt"))
	interceptGit(t, `for arg do
    if [ "$arg" = "--pathspec-file-nul" ]; then
        rm -- "$RACE_FILE" || exit 1
        break
    fi
done`)
	if _, err := r.Commit(nil, nil); err == nil || !strings.Contains(err.Error(), "during staging") {
		t.Fatalf("expected aborted staging, got %v", err)
	}
	if get(t, r.Root, ".git/index") != index || gitTest(t, r, "rev-parse", "HEAD") != head {
		t.Fatal("failed commit changed index or HEAD")
	}
}

func TestPublishOfflineStorageRuleChange(t *testing.T) {
	base := sandbox(t)
	a, b := repoPair(t, base)
	opts := a.Options
	opts.MIME = ""
	var e error
	a, e = Setup(a.Root, opts)
	check(t, e)
	check(t, a.Peer("b", b.Root))
	put(t, a.Root, "photo.jpg", "previously inline")
	commitTest(t, a)
	check(t, a.Peer("b", filepath.Join(base, "asleep")))
	opts.MIME = "image/*"
	a, e = Setup(a.Root, opts)
	check(t, e)
	commitTest(t, a)
	check(t, a.Peer("b", b.Root))
	if _, e = a.Sync(); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Payload("photo.jpg"); e != nil {
		t.Fatal(e)
	}
}

func TestSeparateGitDirResolvesBeforeInit(t *testing.T) {
	base := sandbox(t)
	for _, tc := range []struct {
		name, target, suffix string
		accept               bool
	}{
		{"equal", "data", "", false},
		{"nested", "data", "new/metadata", false},
		{"external", "other", "metadata", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(base, tc.name)
			root := filepath.Join(dir, "data")
			target := filepath.Join(dir, tc.target)
			if err := os.MkdirAll(target, 0755); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(dir, "alias")
			if err := os.Symlink(target, alias); err != nil {
				t.Fatal(err)
			}
			opts := Defaults()
			opts.GitDir = filepath.Join(alias, tc.suffix)
			r, err := Setup(root, opts)
			if tc.accept {
				if err != nil {
					t.Fatal(err)
				}
				if r.State != filepath.Join(target, tc.suffix, "muh-disk") {
					t.Fatal(r.State)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "outside") {
				t.Fatalf("unexpected enrollment: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(root, ".git")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("git init touched the worktree: %v", err)
			}
		})
	}
}

func TestNoopCommitPreservesAndRepairsBlobState(t *testing.T) {
	r := setupTest(t, filepath.Join(sandbox(t), "files"))
	const path, want = "line\nbreak.jpg", "original"
	put(t, r.Root, path, want)
	commitTest(t, r)
	obj, err := r.Payload(path)
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(r.State, "stage", obj.Hash)
	baseline := filepath.Join(r.State, "baseline", recordName(path))
	for _, name := range []string{stage, baseline} {
		old, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer old.Close()
		before, err := old.Stat()
		if err != nil {
			t.Fatal(err)
		}
		commitTest(t, r)
		after, err := os.Stat(name)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("unchanged %q replaced: %v", name, err)
		}
	}
	for _, damage := range []func() error{
		func() error { return os.Remove(stage) },
		func() error { return os.WriteFile(stage, []byte("damaged!"), 0600) },
	} {
		if err := damage(); err != nil {
			t.Fatal(err)
		}
		commitTest(t, r)
		if got := get(t, filepath.Dir(stage), obj.Hash); got != want {
			t.Fatal("damaged stage not repaired:", got)
		}
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	opts := r.Options
	opts.Stage = false
	r, err = Setup(r.Root, opts)
	if err != nil {
		t.Fatal(err)
	}
	commitTest(t, r)
	if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unstaged commit wrote a stage: %v", err)
	}

	// The committed pointer must still be validated without local bytes or peers.
	if err := os.Remove(filepath.Join(r.Root, path)); err != nil {
		t.Fatal(err)
	}
	put(t, r.Root, pointerDir+path, "broken metadata")
	gitTest(t, r, "commit", "-am", "external edit")
	if _, err := r.Commit(nil, nil); err == nil || !strings.Contains(err.Error(), "invalid pointer") {
		t.Fatalf("corrupt committed pointer accepted: %v", err)
	}
}
