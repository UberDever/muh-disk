package gitstore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func scheduled(t *testing.T, from, to string, allow AdditionFilter) error {
	t.Helper()
	var buf bytes.Buffer
	check(t, Export(from, &buf))
	head, err := Head(from)
	check(t, err)
	return IntegrateScheduled(to, "peer", head, &buf, allow)
}

func TestScheduledIntegrationProjectsOnlyIndependentAdditions(t *testing.T) {
	for _, kind := range []string{"worktree", "index", "diverged branches"} {
		t.Run(kind, func(t *testing.T) {
			peer, local := repo(t), repo(t)
			for _, p := range []string{"shared", "peer-delete", "peer-change", "local-delete"} {
				snapshot(t, peer, p, "base")
			}
			check(t, transfer(t, peer, local))
			if kind == "diverged branches" {
				snapshot(t, local, "shared", "local revision")
			} else {
				write(t, local, "shared", "local revision")
			}
			if kind == "index" {
				check(t, Stage(local, []string{"shared"}))
				write(t, local, "shared", "base")
			}
			// local-delete still exists in the peer tip, but is not a new peer file.
			check(t, os.Remove(filepath.Join(local, "local-delete")))
			check(t, Untrack(local, []string{"local-delete"}))
			check(t, CommitOnly(local, "local deletion", []string{"local-delete"}))
			check(t, os.Remove(filepath.Join(peer, "peer-delete")))
			check(t, Untrack(peer, []string{"peer-delete"}))
			snapshot(t, peer, "shared", "peer revision")
			snapshot(t, peer, "peer-change", "peer change")
			snapshot(t, peer, "new.txt", "new file")
			snapshot(t, peer, "collides", "new peer file")
			snapshot(t, peer, ".muh-disk/deleted/item", "d(v[1B]2[1B]x)")
			write(t, local, "collides", "private")
			write(t, local, "unrelated", "queued")
			check(t, Stage(local, []string{"unrelated"}))
			write(t, local, "unrelated", "further edit")
			if err := scheduled(t, peer, local, nil); !errors.Is(err, ErrNeedsReview) {
				t.Fatalf("want review, got %v", err)
			}
			if read(t, local, "new.txt") != "new file" || read(t, local, "collides") != "private" || read(t, local, "peer-delete") != "base" || read(t, local, "peer-change") != "base" || read(t, local, "unrelated") != "further edit" {
				t.Fatal("wrong projected worktree")
			}
			for _, p := range []string{"local-delete", ".muh-disk/deleted/item"} {
				if _, err := os.Stat(filepath.Join(local, p)); !os.IsNotExist(err) {
					t.Fatalf("projected %s", p)
				}
			}
			first, err := Head(local)
			check(t, err)
			remote, err := Head(peer)
			check(t, err)
			if read(t, local, ".git/"+trackingRef("peer")) != remote+"\n" {
				t.Fatal("lost fetched peer tip")
			}
			if err := scheduled(t, peer, local, nil); !errors.Is(err, ErrNeedsReview) {
				t.Fatalf("lost outstanding review: %v", err)
			}
			again, err := Head(local)
			check(t, err)
			if again != first {
				t.Fatal("repeat changed projected HEAD")
			}
			fresh := repo(t)
			check(t, transfer(t, local, fresh))
			if _, err := os.Stat(filepath.Join(fresh, "unrelated")); !os.IsNotExist(err) {
				t.Fatal("published local index")
			}
			check(t, Commit(local, "explicitly save index"))
			check(t, transfer(t, local, fresh))
			if read(t, fresh, "unrelated") != "queued" {
				t.Fatal("lost local index")
			}
			if kind == "index" && read(t, fresh, "shared") != "local revision" {
				t.Fatal("lost staged conflict")
			}
		})
	}
}

func TestScheduledLogicalDisputeAndManualIntegration(t *testing.T) {
	peer, local := repo(t), repo(t)
	snapshot(t, peer, ".muh-disk/blobs/key", "b(v[1B]2[1B]x[1B]c[1B]1)")
	snapshot(t, peer, "ok", "independent")
	allow := func(path string, payload []byte) (bool, error) {
		if path == ".muh-disk/blobs/key" {
			if string(payload) != "b(v[1B]2[1B]x[1B]c[1B]1)" {
				t.Fatalf("wrong registry bytes: %q", payload)
			}
			return false, fmt.Errorf("%w: logical path %q has local data", ErrNeedsReview, "photo.jpg")
		}
		if payload != nil {
			t.Fatal("read ordinary Git blob as a record")
		}
		return true, nil
	}
	if err := scheduled(t, peer, local, allow); !errors.Is(err, ErrNeedsReview) || !strings.Contains(err.Error(), "photo.jpg") {
		t.Fatalf("logical collision: %v", err)
	}
	if read(t, local, "ok") != "independent" {
		t.Fatal("missing projected file")
	}
	if _, err := os.Stat(filepath.Join(local, ".muh-disk", "blobs", "key")); !os.IsNotExist(err) {
		t.Fatal("installed denied record")
	}
	check(t, transfer(t, peer, local))
	if read(t, local, ".muh-disk/blobs/key") != "b(v[1B]2[1B]x[1B]c[1B]1)" {
		t.Fatal("full peer revision unavailable for manual merge")
	}
}

func TestScheduledAppliesCleanPeerRevisions(t *testing.T) {
	peer, local := repo(t), repo(t)
	snapshot(t, peer, "edit", "original")
	snapshot(t, peer, "remove", "obsolete")
	check(t, scheduled(t, peer, local, nil))
	check(t, os.Remove(filepath.Join(peer, "remove")))
	check(t, Untrack(peer, []string{"remove"}))
	snapshot(t, peer, "edit", "changed")
	check(t, scheduled(t, peer, local, nil))
	if read(t, local, "edit") != "changed" {
		t.Fatal("missing clean peer update")
	}
	if _, err := os.Stat(filepath.Join(local, "remove")); !os.IsNotExist(err) {
		t.Fatal("clean peer deletion missing")
	}
}
