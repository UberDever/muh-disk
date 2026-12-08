package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestReviewedDecisionsSurviveIndexLockAndRestart(t *testing.T) {
	for _, name := range []string{"photo.jpg", "note.txt"} {
		t.Run(name, func(t *testing.T) {
			root, n := setup(t)
			stage := func(deletes, restores []string) error {
				return StageReviewed(t.Context(), root, n, deletes, restores, DefaultRules(), nil, nil)
			}
			commit := func() { check(t, gitstore.Commit(root, "reviewed")) }
			payload := filepath.Join(root, name)
			lock := filepath.Join(root, ".git", "index.lock")
			writeFile(t, payload, []byte("original"))
			check(t, stage(nil, nil))
			commit()
			check(t, os.Remove(payload))
			for _, del := range []bool{true, false} {
				var deletes, restores []string
				if del {
					deletes = []string{name}
				} else {
					restores = []string{name}
					writeFile(t, payload, []byte("restored"))
				}
				writeFile(t, lock, []byte("other writer"))
				if err := stage(deletes, restores); err == nil {
					t.Fatal("staged despite foreign lock")
				}
				missing, again, err := Decisions(root)
				check(t, err)
				if del && len(missing) != 1 || !del && len(again) != 1 {
					t.Fatalf("lost review after lock: missing=%v restored=%v", missing, again)
				}
				check(t, os.Remove(lock))
				check(t, RecoverReviewed(root))
				check(t, stage(deletes, restores))
				// Repeat the saved request after staging but before its engine checkpoint.
				if !del {
					writeFile(t, payload, []byte("later unstaged edit"))
				}
				check(t, stage(deletes, restores))
				commit()
				markers, err := gitstore.FilesAtHead(root, tombstones)
				check(t, err)
				blobs, err := List(root)
				check(t, err)
				if (len(markers) == 1) != del || (len(blobs) == 1) != (name == "photo.jpg" && !del) {
					t.Fatalf("wrong registry: %v %v", markers, blobs)
				}
				if !del {
					if name == "photo.jpg" && blobs[0].Size != int64(len("restored")) {
						t.Fatal("queued retry approved later change")
					}
					raw, err := os.ReadFile(payload)
					check(t, err)
					if string(raw) != "later unstaged edit" {
						t.Fatal("lost edit")
					}
				}
			}
		})
	}
}

func TestRecoverReviewedIndexPublication(t *testing.T) {
	root, n := setup(t)
	name := "trip.jpg"
	b := makeBlob(t, n, name, []byte("image"))
	ptr := filepath.Join(pointers, key(name))
	target, err := encode('b', b.Path, b.CID, "5")
	check(t, err)
	j := reviewedIntent{Records: map[string]reviewedRecord{ptr: {Target: target}}}
	journal, err := json.Marshal(j)
	check(t, err)
	save := func() { check(t, createRecord(root, reviewedJournal, journal)) }
	save()
	check(t, RecoverReviewed(root)) // failed before index rename
	if _, err := readRecord(root, ptr); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("working pointer before publish: %v", err)
	}
	save()
	check(t, gitstore.StageRecords(root, []string{ptr}, nil, map[string][]byte{ptr: target}, nil))
	other, err := encode('b', b.Path, b.CID, "6")
	check(t, err)
	check(t, putRecord(root, ptr, other))
	if err := RecoverReviewed(root); err == nil {
		t.Fatal("replaced a different working pointer")
	}
	got, err := readRecord(root, ptr)
	check(t, err)
	if !bytes.Equal(other, got) {
		t.Fatal("lost changed pointer")
	}
	check(t, removeRecord(root, ptr))
	check(t, RecoverReviewed(root))
	check(t, RecoverReviewed(root))
	got, err = readRecord(root, ptr)
	check(t, err)
	if !bytes.Equal(target, got) {
		t.Fatal("missing recovered pointer")
	}
}

func TestOlderReviewedRegistrySplitNeedsExplicitDecision(t *testing.T) {
	root, n := setup(t)
	const p = "photo.jpg"
	file := filepath.Join(root, p)
	marker, ptr := filepath.Join(tombstones, key(p)), filepath.Join(pointers, key(p))
	stage := func(deletes, restores []string) {
		check(t, StageReviewed(t.Context(), root, n, deletes, restores, DefaultRules(), nil, nil))
		check(t, gitstore.Commit(root, "reviewed"))
	}
	writeFile(t, file, []byte("image"))
	stage(nil, nil)
	raw, err := readRecord(root, ptr)
	check(t, err)
	tomb, err := encode('d', p)
	check(t, err)
	check(t, os.Remove(file))
	check(t, putRecord(root, marker, tomb))
	check(t, removeRecord(root, ptr))
	stage(nil, nil)
	stage([]string{p}, nil)
	blobs, err := List(root)
	check(t, err)
	if len(blobs) != 0 {
		t.Fatal("old deletion still lists pointer")
	}
	writeFile(t, file, []byte("image"))
	check(t, putRecord(root, ptr, raw))
	check(t, removeRecord(root, marker))
	stage(nil, nil)
	blobs, err = List(root)
	check(t, err)
	if len(blobs) != 0 {
		t.Fatal("unapproved old restore")
	}
	stage(nil, []string{p})
	markers, err := gitstore.FilesAtHead(root, tombstones)
	check(t, err)
	blobs, err = List(root)
	check(t, err)
	if len(blobs) != 1 || len(markers) != 0 {
		t.Fatalf("old restore left %v %v", blobs, markers)
	}
}

func TestReviewRejectsCollidingGitStagesDuringScan(t *testing.T) {
	for _, test := range []string{"changed pointer", "new ordinary file", "new pointer", "disjoint stage"} {
		t.Run(test, func(t *testing.T) {
			root, n := setup(t)
			p := "photo.jpg"
			if test == "new pointer" {
				p = "note.txt"
			}
			writeText(t, root, p, "source")
			ptr := filepath.Join(pointers, key(p))
			var deletes []string
			if test == "changed pointer" {
				check(t, StageReviewed(t.Context(), root, n, nil, nil, DefaultRules(), nil, nil))
				check(t, gitstore.Commit(root, "initial"))
				check(t, os.Remove(filepath.Join(root, p)))
				deletes = []string{p}
			}
			phase := func(string) {
				switch test {
				case "changed pointer", "new pointer":
					original, err := workingRecord(root, ptr)
					check(t, err)
					b := makeBlob(t, n, p, []byte("external"))
					raw, err := encode('b', p, b.CID, "8")
					check(t, err)
					check(t, putRecord(root, ptr, raw))
					check(t, gitstore.Stage(root, []string{ptr}))
					if original == nil {
						check(t, removeRecord(root, ptr))
					} else {
						check(t, putRecord(root, ptr, original))
					}
				case "new ordinary file":
					check(t, gitstore.Stage(root, []string{p}))
				case "disjoint stage":
					writeText(t, root, "editor.txt", "external")
					check(t, gitstore.Stage(root, []string{"editor.txt"}))
				}
			}
			err := StageReviewed(t.Context(), root, n, deletes, nil, DefaultRules(), nil, phase)
			if test == "disjoint stage" {
				check(t, err)
				tracked, err := gitstore.Tracked(root)
				check(t, err)
				if !slices.Contains(tracked, "editor.txt") || !slices.Contains(tracked, ptr) {
					t.Fatalf("missing stage: %v", tracked)
				}
			} else if err == nil {
				t.Fatal("overwrote a concurrent stage")
			}
		})
	}
}

func TestReviewRechecksSelectedWorktreeFiles(t *testing.T) {
	root, n := setup(t)
	const p = "notes.txt"
	file := filepath.Join(root, p)
	writeText(t, root, p, "original")
	stage := func(deletes, restores []string, phase func(string)) error {
		return StageReviewed(t.Context(), root, n, deletes, restores, DefaultRules(), nil, phase)
	}
	check(t, stage(nil, nil, nil))
	check(t, gitstore.Commit(root, "initial"))
	check(t, os.Remove(file))
	replace := func(string) { writeText(t, root, p, "newer bytes") }
	if err := stage([]string{p}, nil, replace); err == nil {
		t.Fatal("published reappearing file with deletion")
	}
	check(t, os.Remove(file))
	check(t, stage([]string{p}, nil, nil))
	check(t, gitstore.Commit(root, "delete"))
	writeText(t, root, p, "restored")
	if err := stage(nil, []string{p}, replace); err == nil {
		t.Fatal("accepted changed restoration")
	}
	markers, err := gitstore.FilesAtIndex(root, tombstones)
	check(t, err)
	raw, err := os.ReadFile(file)
	check(t, err)
	if len(markers) != 1 || string(raw) != "newer bytes" {
		t.Fatalf("lost prior decision or changed bytes: %v %q", markers, raw)
	}
}
