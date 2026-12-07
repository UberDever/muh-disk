package gitstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDirectoryReplacementPreservesLocalFiles(t *testing.T) {
	for _, diverged := range []bool{false, true} {
		history := "fast-forward"
		if diverged {
			history = "merge"
		}
		for _, kind := range []string{"untracked", "ignored", "unstaged", "index-only child"} {
			t.Run(history+"/"+kind, func(t *testing.T) {
				peer, local := repo(t), repo(t)
				snapshot(t, peer, "dir/tracked", "base")
				snapshot(t, peer, ".gitignore", "ignored\n")
				check(t, transfer(t, peer, local))
				if diverged {
					snapshot(t, local, "branch", "local branch")
				}
				check(t, os.RemoveAll(filepath.Join(peer, "dir")))
				check(t, Untrack(peer, []string{"dir/tracked"}))
				snapshot(t, peer, "dir", "incoming")
				snapshot(t, peer, "another", "incoming file")
				path := "dir/" + kind
				if kind == "unstaged" {
					path = "dir/tracked"
				}
				write(t, local, path, "local bytes")
				if kind == "index-only child" {
					check(t, Stage(local, []string{path}))
					check(t, os.Remove(filepath.Join(local, path)))
				}
				before, err := Head(local)
				check(t, err)
				if err := transfer(t, peer, local); !errors.Is(err, ErrConflict) {
					t.Errorf("expected conflict, got %v", err)
				}
				after, err := Head(local)
				check(t, err)
				if before != after {
					t.Error("advanced local branch")
				}
				if _, err = os.Stat(filepath.Join(local, "another")); !os.IsNotExist(err) {
					t.Error("partially applied another checkout path")
				}
				tracked := "base"
				if kind == "unstaged" {
					tracked = "local bytes"
				}
				if read(t, local, "dir/tracked") != tracked {
					t.Error("lost tracked worktree contents")
				}
				if kind == "index-only child" {
					check(t, Commit(local, "save staged bytes"))
					fresh := repo(t)
					check(t, transfer(t, local, fresh))
					if read(t, fresh, path) != "local bytes" {
						t.Fatal("lost staged file")
					}
				} else if read(t, local, path) != "local bytes" {
					t.Fatal("lost local file")
				}
			})
		}
	}
}

func TestIntegrationPreservesUnstagedDeletion(t *testing.T) {
	peer, local := repo(t), repo(t)
	snapshot(t, peer, "tracked", "base")
	check(t, transfer(t, peer, local))
	check(t, os.Remove(filepath.Join(local, "tracked")))
	snapshot(t, peer, "tracked", "incoming")
	before, err := Head(local)
	check(t, err)
	if err := transfer(t, peer, local); !errors.Is(err, ErrConflict) {
		t.Errorf("expected conflict, got %v", err)
	}
	after, err := Head(local)
	check(t, err)
	if before != after {
		t.Error("advanced local branch")
	}
	if _, err := os.Stat(filepath.Join(local, "tracked")); !os.IsNotExist(err) {
		t.Errorf("undid unstaged deletion: %v", err)
	}
}

func TestIntegrationPreservesIndexOnlyParent(t *testing.T) {
	peer, local := repo(t), repo(t)
	snapshot(t, peer, "dir/incoming", "from peer")
	write(t, local, "dir", "for index")
	check(t, Stage(local, []string{"dir"}))
	check(t, os.Remove(filepath.Join(local, "dir")))
	if err := transfer(t, peer, local); !errors.Is(err, ErrConflict) {
		t.Errorf("expected conflict, got %v", err)
	}
	if after, err := Head(local); err != nil || after != "" {
		t.Fatalf("unexpected HEAD %q: %v", after, err)
	}
	check(t, Commit(local, "save reviewed file"))
	fresh := repo(t)
	check(t, transfer(t, local, fresh))
	if read(t, fresh, "dir") != "for index" {
		t.Fatal("lost staged parent file")
	}
}

func TestIntegrationVerifiesEditedBytesEvenWhenSizeAndMtimeMatch(t *testing.T) {
	for _, mode := range []string{"manual", "scheduled"} {
		t.Run(mode, func(t *testing.T) {
			peer, local := repo(t), repo(t)
			snapshot(t, peer, "tracked", "base")
			check(t, transfer(t, peer, local))
			p := filepath.Join(local, "tracked")
			timestamp := time.Unix(946684800, 0)
			check(t, os.Chtimes(p, timestamp, timestamp))
			check(t, Stage(local, []string{"tracked"}))
			write(t, local, "tracked", "edit")
			check(t, os.Chtimes(p, timestamp, timestamp))
			snapshot(t, peer, "tracked", "peer")
			snapshot(t, peer, "independent", "new")
			if mode == "scheduled" {
				if err := scheduled(t, peer, local, nil); !errors.Is(err, ErrNeedsReview) {
					t.Errorf("expected review, got %v", err)
				}
				if read(t, local, "independent") != "new" {
					t.Fatal("missing projected file")
				}
			} else if err := transfer(t, peer, local); !errors.Is(err, ErrConflict) {
				t.Errorf("expected conflict, got %v", err)
			}
			if read(t, local, "tracked") != "edit" {
				t.Fatal("overwrote a same-size edit with preserved mtime")
			}
		})
	}
}

func TestIntegrationAllowsCleanDirectoryReplacement(t *testing.T) {
	peer, local := repo(t), repo(t)
	snapshot(t, peer, "a/child", "one")
	check(t, transfer(t, peer, local))
	check(t, os.RemoveAll(filepath.Join(peer, "a")))
	check(t, Untrack(peer, []string{"a/child"}))
	snapshot(t, peer, "a", "two")
	check(t, scheduled(t, peer, local, nil))
	if read(t, local, "a") != "two" {
		t.Fatal("directory was not replaced")
	}
	check(t, os.Remove(filepath.Join(peer, "a")))
	check(t, Untrack(peer, []string{"a"}))
	snapshot(t, peer, "a/child", "three")
	check(t, scheduled(t, peer, local, nil))
	if read(t, local, "a/child") != "three" {
		t.Fatal("file was not replaced")
	}
}

func TestScheduledCaseInsensitiveStagedParent(t *testing.T) {
	peer, local := repo(t), repo(t)
	config, err := os.OpenFile(filepath.Join(local, ".git/config"), os.O_APPEND|os.O_WRONLY, 0)
	check(t, err)
	_, err = config.WriteString("\n[core]\n\tignoreCase = true\n")
	check(t, err)
	check(t, config.Close())
	snapshot(t, peer, "album/incoming", "photo")
	snapshot(t, peer, "independent", "new")
	write(t, local, "Album", "in index")
	check(t, Stage(local, []string{"Album"}))
	check(t, os.Remove(filepath.Join(local, "Album")))
	if err := scheduled(t, peer, local, nil); !errors.Is(err, ErrNeedsReview) {
		t.Fatalf("want review for case-insensitive overlap, got %v", err)
	}
	if read(t, local, "independent") != "new" {
		t.Fatal("missing independent addition")
	}
	if _, err := os.Stat(filepath.Join(local, "album/incoming")); !os.IsNotExist(err) {
		t.Fatal("installed incoming child of staged file")
	}
	check(t, Commit(local, "save staged bytes"))
	fresh := repo(t)
	check(t, transfer(t, local, fresh))
	if read(t, fresh, "Album") != "in index" {
		t.Fatal("lost case-insensitive staged parent")
	}
}

func TestCheckoutAdoptsIdenticalFilesInPlace(t *testing.T) {
	for _, retry := range []bool{false, true} {
		peer, local := repo(t), repo(t)
		for _, name := range []string{"notes/a.md", "notes/b.md"} {
			snapshot(t, peer, name, "same")
			write(t, local, name, "same")
		}
		original, err := os.Stat(filepath.Join(local, "notes/a.md"))
		check(t, err)
		if retry {
			write(t, local, "notes/b.md", "edit")
			if err := transfer(t, peer, local); !errors.Is(err, ErrConflict) {
				t.Fatalf("want conflict, got %v", err)
			}
			paths, err := Tracked(local)
			check(t, err)
			if len(paths) != 0 || read(t, local, "notes/b.md") != "edit" {
				t.Fatal("partial checkout")
			}
			write(t, local, "notes/b.md", "same")
		}
		check(t, transfer(t, peer, local))
		now, err := os.Stat(filepath.Join(local, "notes/a.md"))
		check(t, err)
		if !os.SameFile(original, now) || original.ModTime() != now.ModTime() {
			t.Fatal("rewrote matching copy")
		}
		paths, err := Tracked(local)
		check(t, err)
		if len(paths) != 2 {
			t.Fatalf("missing Git entries: %v", paths)
		}
		changes, err := ChangedTracked(local)
		check(t, err)
		if len(changes) != 0 {
			t.Fatalf("matching paths reported dirty: %v", changes)
		}
		// An already tracked copy can also reach the peer's new bytes independently.
		write(t, local, "notes/a.md", "new version")
		edited, err := os.Stat(filepath.Join(local, "notes/a.md"))
		check(t, err)
		snapshot(t, peer, "notes/a.md", "new version")
		check(t, transfer(t, peer, local))
		now, err = os.Stat(filepath.Join(local, "notes/a.md"))
		check(t, err)
		if !os.SameFile(edited, now) {
			t.Fatal("rewrote matching tracked file")
		}
	}
}

func TestReviewTrackedVerifiesBytesWithUntrustedClock(t *testing.T) {
	root := repo(t)
	snapshot(t, root, "note", "old note")
	file := filepath.Join(root, "note")
	before, err := os.Stat(file)
	check(t, err)
	write(t, root, "note", "new note")
	check(t, os.Chtimes(file, before.ModTime(), before.ModTime()))
	changed, err := ReviewTracked(root, 0, 0, map[string]bool{"note": true})
	check(t, err)
	if changed["note"] != "modified" {
		t.Fatal(changed)
	}
	clean, err := CleanIndexPaths(root, 0, 0)
	check(t, err)
	if len(clean) != 0 {
		t.Fatal(clean)
	}
}
