package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestRemoveReviewedFromDeviceKeepsGitAndJobs(t *testing.T) {
	e := testRepo(t, "local")
	ctx := t.Context()
	for _, p := range []string{"restored.jpg", "modified.md"} {
		scheduledWrite(t, e, p, "initial")
	}
	retentionCommand(t, e, "repo", "commit")
	check(t, os.Remove(filepath.Join(e.root, "restored.jpg")))
	retentionCommand(t, e, "repo", "commit", "--delete", "restored.jpg")
	for _, p := range []string{"restored.jpg", "modified.md", "added.jpg", "unrelated"} {
		scheduledWrite(t, e, p, "current")
	}
	check(t, gitstore.Stage(e.root, []string{"unrelated"}))
	gitdir := filepath.Join(e.root, ".git")
	index, err := os.ReadFile(filepath.Join(gitdir, "index"))
	check(t, err)
	head, err := gitstore.Head(e.root)
	check(t, err)
	jobs := e.TransferJobs()
	_, rows, err := e.ReviewFiles(ctx)
	check(t, err)
	for p, wantKind := range map[string]string{"restored.jpg": "restored", "modified.md": "modified", "added.jpg": "added"} {
		if rows[p].Kind != wantKind || rows[p].SHA256 != "" {
			t.Fatal(rows)
		}
		r, err := e.PrepareLocalRemoval(ctx, rows[p])
		check(t, err)
		if err = e.RemoveFromDevice(ctx, r); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if _, err = os.Stat(filepath.Join(e.root, p)); !os.IsNotExist(err) {
			t.Fatal(p, err)
		}
	}
	now, err := gitstore.Head(e.root)
	if err != nil || now != head {
		t.Fatal(now, err)
	}
	newIndex, err := os.ReadFile(filepath.Join(gitdir, "index"))
	if err != nil || !bytes.Equal(index, newIndex) || !reflect.DeepEqual(jobs, e.TransferJobs()) {
		t.Fatal("local removal modified repository state", err)
	}
	scheduledWrite(t, e, "restored.jpg", "reappeared")
	_, again, err := e.ReviewFiles(ctx)
	if err != nil || again["restored.jpg"].Kind != "restored" {
		t.Fatal(again, err)
	}
}

func TestLocalRemovalRefusesStaleReview(t *testing.T) {
	for _, what := range []string{"edited", "replacement", "parent", "symlink", "committed", "digest"} {
		t.Run(what, func(t *testing.T) {
			e := testRepo(t, "local")
			ctx := t.Context()
			const p = "folder/file.md"
			full := filepath.Join(e.root, p)
			scheduledWrite(t, e, p, "before")
			_, rows, err := e.ReviewFiles(ctx)
			check(t, err)
			r, err := e.PrepareLocalRemoval(ctx, rows[p])
			check(t, err)
			want := "before"
			switch what {
			case "edited":
				st, err := os.Stat(full)
				check(t, err)
				want = "change"
				scheduledWrite(t, e, p, want)
				check(t, os.Chtimes(full, st.ModTime(), st.ModTime()))
			case "replacement":
				check(t, os.Rename(full, full+".old"))
				scheduledWrite(t, e, p, want)
			case "parent":
				parent := filepath.Dir(full)
				check(t, os.Rename(parent, parent+".old"))
				check(t, os.Mkdir(parent, 0700))
				check(t, os.Link(filepath.Join(parent+".old", filepath.Base(full)), full))
			case "symlink":
				outside := t.TempDir()
				check(t, os.WriteFile(filepath.Join(outside, "file.md"), []byte(want), 0600))
				parent := filepath.Dir(full)
				check(t, os.Rename(parent, parent+".old"))
				check(t, os.Symlink(outside, parent))
			case "committed":
				retentionCommand(t, e, "repo", "commit")
			case "digest":
				r.SHA256 = string(bytes.Repeat([]byte{'0'}, 64))
			}
			if err = e.RemoveFromDevice(ctx, r); err == nil {
				t.Fatal("removed stale review")
			}
			data, err := os.ReadFile(full)
			if err != nil || string(data) != want {
				t.Fatal(string(data), err)
			}
		})
	}
}
