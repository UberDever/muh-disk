package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestInterruptedScheduledIndexWrite(t *testing.T) {
	root, n := setup(t)
	for _, p := range []string{"mine.txt", "planned.txt", "changed.txt"} {
		check(t, os.WriteFile(filepath.Join(root, p), []byte("original"), 0600))
	}
	check(t, gitstore.Stage(root, []string{"mine.txt"}))
	plan, err := gitstore.PlanAdditions(root, []string{"mine.txt", "planned.txt", "changed.txt"}, nil)
	if err != nil || len(plan) != 2 {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	raw, err := json.Marshal(plan)
	check(t, err)
	check(t, createRecord(root, additionsJournal, raw))
	// The index reached disk, then the process stopped before updating HEAD.
	check(t, gitstore.Stage(root, []string{"planned.txt", "changed.txt"}))
	check(t, os.WriteFile(filepath.Join(root, "changed.txt"), []byte("user stage"), 0600))
	check(t, gitstore.Stage(root, []string{"changed.txt"}))
	check(t, CommitAdditions(t.Context(), root, n, DefaultRules(), nil))
	before, err := gitstore.Head(root)
	if err != nil || before == "" {
		t.Fatalf("resume head: %s %v", before, err)
	}
	if _, err := os.Stat(filepath.Join(root, additionsJournal)); !os.IsNotExist(err) {
		t.Fatalf("journal not closed: %v", err)
	}
	changes, err := gitstore.ChangedTracked(root)
	if err != nil || changes["mine.txt"] != "added" || changes["changed.txt"] != "added" || changes["planned.txt"] != "" {
		t.Fatalf("resume touched user stages: %v %v", changes, err)
	}
	check(t, CommitAdditions(t.Context(), root, n, DefaultRules(), nil))
	after, _ := gitstore.Head(root)
	if before != after {
		t.Fatal("second run created another commit")
	}
}

func TestScheduledRecoveryRespectsLiveLogicalPaths(t *testing.T) {
	for _, tc := range []struct {
		name, pending, existing string
		pendingBlob             bool
		registry                string
	}{
		{"pointer vs staged ordinary", "photo.jpg", "photo.jpg", true, ""},
		{"ordinary vs working pointer", "note.txt", "note.txt", false, "working"},
		{"ordinary vs staged-only pointer", "note.txt", "note.txt", false, "index"},
		{"pointer vs committed tombstone", "photo.jpg", "photo.jpg", true, "deletion"},
		{"ordinary under pointer", "docs/note.txt", "docs", false, "working"},
		{"ordinary above pointer", "docs", "docs/note.txt", false, "working"},
		{"pointer vs staged alias", "photo.jpg", "Photo.JPG", true, ""},
		{"pointer under staged parent", "dir/photo.jpg", "dir", true, ""},
		{"pointer above staged child", "folder.jpg", "folder.jpg/child", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, n := setup(t)
			save := func(p string) {
				t.Helper()
				p = filepath.Join(root, p)
				check(t, os.MkdirAll(filepath.Dir(p), 0700))
				check(t, os.WriteFile(p, []byte("data"), 0600))
			}
			config, err := os.OpenFile(filepath.Join(root, ".git/config"), os.O_APPEND|os.O_WRONLY, 0)
			check(t, err)
			_, err = config.WriteString("\n[core]\n\tignorecase = true\n")
			check(t, err)
			check(t, config.Close())
			save("free.txt")
			save(tc.pending)
			b := makeBlob(t, n, tc.pending, []byte("data"))
			record := func(p string) (string, []byte) {
				t.Helper()
				raw, err := encode('b', p, b.CID, "4")
				check(t, err)
				return filepath.Join(pointers, key(p)), raw
			}
			paths := []string{"free.txt", tc.pending}
			records := map[string][]byte{}
			if tc.pendingBlob {
				ptr, raw := record(tc.pending)
				paths[1] = ptr
				records[ptr] = raw
			}
			plan, err := gitstore.PlanAdditions(root, paths, records)
			check(t, err)
			raw, err := json.Marshal(plan)
			check(t, err)
			check(t, createRecord(root, additionsJournal, raw))
			if tc.registry != "" {
				ptr, raw := record(tc.existing)
				if tc.registry == "deletion" {
					ptr = filepath.Join(tombstones, key(tc.existing))
					raw, err = encode('d', tc.existing)
					check(t, err)
				}
				check(t, createRecord(root, ptr, raw))
				switch tc.registry {
				case "index":
					check(t, gitstore.Stage(root, []string{ptr}))
					check(t, removeRecord(root, ptr))
				case "deletion":
					stageAndCommit(t, root, []string{ptr}, "already deleted")
					check(t, gitstore.Untrack(root, []string{ptr}))
					check(t, removeRecord(root, ptr))
				}
			} else {
				// An editor can stage an entry whose visible bytes are subsequently moved.
				if tc.existing != tc.pending {
					check(t, os.RemoveAll(filepath.Join(root, tc.pending)))
					if !strings.Contains(tc.existing, "/") {
						check(t, os.RemoveAll(filepath.Join(root, tc.existing)))
					}
					save(tc.existing)
				}
				check(t, gitstore.Stage(root, []string{tc.existing}))
				if tc.existing != tc.pending {
					check(t, os.RemoveAll(filepath.Join(root, strings.Split(tc.existing, "/")[0])))
					save(tc.pending)
				}
			}
			check(t, CommitAdditions(t.Context(), root, n, DefaultRules(), nil))
			files, err := gitstore.FilesAtHead(root, pointers)
			check(t, err)
			if len(files) != 0 {
				t.Fatalf("committed disputed pointer: %v", files)
			}
			if tc.pendingBlob {
				ptr, _ := record(tc.pending)
				if _, err := os.Stat(filepath.Join(root, ptr)); !os.IsNotExist(err) {
					t.Fatalf("left a working pointer: %v", err)
				}
			}
			tracked, err := gitstore.Tracked(root)
			check(t, err)
			if !slices.Contains(tracked, "free.txt") {
				t.Fatalf("lost independent addition: %v", tracked)
			}
			if tc.registry != "" && slices.Contains(tracked, tc.pending) {
				t.Fatalf("committed conflicting ordinary file: %v", tracked)
			}
			if tc.registry == "" && !slices.Contains(tracked, tc.existing) {
				t.Fatalf("lost editor's stage: %v", tracked)
			}
		})
	}
}

func TestOldPendingPointerRequiresProvenExpiry(t *testing.T) {
	for _, scenario := range []string{"expired", "externally removed", "missing CAR"} {
		t.Run(scenario, func(t *testing.T) {
			root, n := setup(t)
			const p = "old.jpg"
			data := []byte("old media")
			check(t, os.WriteFile(filepath.Join(root, p), data, 0600))
			cid, err := n.Stage(t.Context(), bytes.NewReader(data))
			check(t, err)
			b := Blob{p, cid, int64(len(data))}
			f, err := os.Open(filepath.Join(root, p))
			check(t, err)
			id, err := identify(f)
			check(t, err)
			check(t, f.Close())
			at := time.Now().UTC()
			state := originState{LocalFile: LocalFile{Blob: b, StagedAt: at}, Original: id}
			check(t, saveOrigin(root, state))
			check(t, remember(root, b))
			raw, err := encode('b', p, cid, strconv.Itoa(len(data)))
			check(t, err)
			ptr := filepath.Join(pointers, key(p))
			plan, err := gitstore.PlanAdditions(root, []string{ptr}, map[string][]byte{ptr: raw})
			check(t, err)
			journal, err := json.Marshal(plan)
			check(t, err)
			check(t, createRecord(root, additionsJournal, journal))
			if scenario == "externally removed" {
				check(t, os.Remove(filepath.Join(root, p)))
			} else {
				check(t, Expire(t.Context(), root, b, at.Add(time.Hour)))
			}
			if scenario == "missing CAR" {
				check(t, n.DropStage(t.Context(), cid))
			}
			err = CommitAdditions(t.Context(), root, n, DefaultRules(), nil)
			if scenario == "missing CAR" {
				if err == nil {
					t.Fatal("accepted missing CAR")
				}
				if _, err := os.Stat(filepath.Join(root, additionsJournal)); err != nil {
					t.Fatal("lost recovery journal", err)
				}
				return
			}
			check(t, err)
			blobs, err := List(root)
			check(t, err)
			if scenario == "expired" && !slices.Equal(blobs, []Blob{b}) || scenario == "externally removed" && len(blobs) > 0 {
				t.Fatal(blobs)
			}
			if _, err := os.Stat(filepath.Join(root, p)); !os.IsNotExist(err) {
				t.Fatal("recreated absent original", err)
			}
		})
	}
}

func TestScheduledRecoveryFinishesCheckpointsAfterCommit(t *testing.T) {
	root, n := setup(t)
	const p = "source.jpg"
	writeText(t, root, p, "source bytes")
	lock := filepath.Join(root, ".git", "index.lock")
	writeFile(t, lock, []byte("external owner"))
	if err := CommitAdditions(t.Context(), root, n, DefaultRules(), nil); err == nil {
		t.Fatal("missing lock error")
	}
	check(t, os.Remove(lock))
	plan, err := readAdditions(root)
	check(t, err)
	if len(plan) != 1 || plan[0].Origin == nil {
		t.Fatalf("missing source identity in intent: %+v", plan)
	}
	a := plan[0]
	check(t, createRecord(root, a.Path, a.Record))
	stageAndCommit(t, root, []string{a.Path}, "completed ref publication")
	check(t, removeRecord(root, a.Path))
	before, err := gitstore.Head(root)
	check(t, err)
	check(t, CommitAdditions(t.Context(), root, n, DefaultRules(), nil))
	after, err := gitstore.Head(root)
	check(t, err)
	raw, err := readRecord(root, a.Path)
	check(t, err)
	origin, err := readOrigin(root, a.Origin.Blob)
	check(t, err)
	matches, err := baselineMatches(root, a.Origin.Blob)
	check(t, err)
	if before != after || !bytes.Equal(raw, a.Record) || !matches || !origin.StagedAt.Equal(a.Origin.StagedAt) || origin.Original != a.Origin.Original {
		t.Fatal("incomplete post-commit recovery", after, origin)
	}
}

func TestScheduledIndexPublicationPreservesDisputedStages(t *testing.T) {
	for _, tc := range []struct {
		name, p            string
		blob, keepOrdinary bool
	}{
		{"pointer stage retained", "photo.jpg", true, false},
		{"ordinary stage retained", "photo.jpg", true, true},
		{"competing pointer retained", "note.txt", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, n := setup(t)
			writeText(t, root, tc.p, "bytes")
			refLock := filepath.Join(root, ".git", "refs", "heads", "main.lock")
			writeFile(t, refLock, []byte("existing Git writer"))
			if err := CommitAdditions(t.Context(), root, n, DefaultRules(), nil); err == nil {
				t.Fatal("wanted ref failure after index publication")
			}
			check(t, os.Remove(refLock))
			ptr := filepath.Join(pointers, key(tc.p))
			if tc.blob {
				check(t, gitstore.Stage(root, []string{tc.p}))
			} else {
				b := makeBlob(t, n, tc.p, []byte("bytes"))
				raw, err := encode('b', b.Path, b.CID, "5")
				check(t, err)
				check(t, createRecord(root, ptr, raw))
				check(t, gitstore.Stage(root, []string{ptr}))
			}
			for _, attempt := range []func() error{
				func() error { return CommitAdditions(t.Context(), root, n, DefaultRules(), nil) },
				func() error { return StageReviewed(t.Context(), root, n, nil, nil, DefaultRules(), nil, nil) },
				func() error { return CommitReviewed(root, "queued review") },
			} {
				if err := attempt(); !errors.Is(err, gitstore.ErrNeedsReview) {
					t.Fatalf("unresolved stage accepted: %v", err)
				}
			}
			stages, err := gitstore.Tracked(root)
			check(t, err)
			if !slices.Contains(stages, tc.p) || !slices.Contains(stages, ptr) {
				t.Fatalf("lost external or scheduled stage: %v", stages)
			}
			if _, err := readAdditions(root); err != nil {
				t.Fatal("lost custody intent", err)
			}
			remove := tc.p
			if tc.keepOrdinary {
				remove = ptr
			}
			check(t, gitstore.Untrack(root, []string{remove}))
			check(t, CommitAdditions(t.Context(), root, n, DefaultRules(), nil))
			check(t, CommitReviewed(root, "resolved"))
			stages, err = gitstore.Tracked(root)
			check(t, err)
			if slices.Contains(stages, tc.p) != tc.keepOrdinary || slices.Contains(stages, ptr) == tc.keepOrdinary {
				t.Fatal("wrong resolved tree", stages)
			}
			if _, err := readAdditions(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("journal survived resolution", err)
			}
		})
	}
}
