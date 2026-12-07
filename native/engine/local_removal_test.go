package engine

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestRemoveReviewedFromDeviceKeepsGitAndJobs(t *testing.T) {
	e := testRepo(t, "local")
	ctx := t.Context()
	for _, p := range []string{"restored.jpg", "modified.md"} {
		scheduledWrite(t, e, p, "initial")
	}
	retentionCommand(t, e, "repo", "commit")
	if err := os.Remove(filepath.Join(e.root, "restored.jpg")); err != nil {
		t.Fatal(err)
	}
	retentionCommand(t, e, "repo", "commit", "--delete", "restored.jpg")
	for _, p := range []string{"restored.jpg", "modified.md", "added.jpg", "unrelated"} {
		scheduledWrite(t, e, p, "current")
	}
	if err := gitstore.Stage(e.root, []string{"unrelated"}); err != nil {
		t.Fatal(err)
	}
	gitdir := filepath.Join(e.root, ".git")
	index, err := os.ReadFile(filepath.Join(gitdir, "index"))
	if err != nil {
		t.Fatal(err)
	}
	head, err := gitstore.Head(e.root)
	if err != nil {
		t.Fatal(err)
	}
	jobs := e.TransferJobs()
	_, rows, err := e.ReviewFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for p, wantKind := range map[string]string{"restored.jpg": "restored", "modified.md": "modified", "added.jpg": "added"} {
		if rows[p].Kind != wantKind || rows[p].SHA256 != "" {
			t.Fatal(rows)
		}
		r, err := e.PrepareLocalRemoval(ctx, rows[p])
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var transported catalog.LocalRemoval
		if err = json.Unmarshal(raw, &transported); err != nil {
			t.Fatal(err)
		}
		if err = e.RemoveFromDevice(ctx, transported); err != nil {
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
			r, err := e.ReviewLocalRemoval(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			want := "before"
			switch what {
			case "edited":
				st, err := os.Stat(full)
				if err != nil {
					t.Fatal(err)
				}
				want = "change"
				scheduledWrite(t, e, p, want)
				if err = os.Chtimes(full, st.ModTime(), st.ModTime()); err != nil {
					t.Fatal(err)
				}
			case "replacement":
				if err = os.Rename(full, full+".old"); err != nil {
					t.Fatal(err)
				}
				scheduledWrite(t, e, p, want)
			case "parent":
				parent := filepath.Dir(full)
				if err = os.Rename(parent, parent+".old"); err != nil {
					t.Fatal(err)
				}
				if err = os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
				if err = os.Link(filepath.Join(parent+".old", filepath.Base(full)), full); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				outside := t.TempDir()
				if err = os.WriteFile(filepath.Join(outside, "file.md"), []byte(want), 0600); err != nil {
					t.Fatal(err)
				}
				parent := filepath.Dir(full)
				if err = os.Rename(parent, parent+".old"); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(outside, parent); err != nil {
					t.Fatal(err)
				}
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
