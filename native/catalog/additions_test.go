package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/UberDever/muh-disk/native/gitstore"
)

func TestInterruptedScheduledIndexWrite(t *testing.T) {
	root, n := setup(t)
	for _, p := range []string{"mine.txt", "planned.txt", "changed.txt"} {
		if err := os.WriteFile(filepath.Join(root, p), []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := gitstore.Stage(root, []string{"mine.txt"}); err != nil {
		t.Fatal(err)
	}
	plan, err := gitstore.PlanAdditions(root, []string{"mine.txt", "planned.txt", "changed.txt"}, nil)
	if err != nil || len(plan) != 2 {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := createRecord(root, additionsJournal, raw); err != nil {
		t.Fatal(err)
	}
	// The index reached disk, then the process stopped before updating HEAD.
	if err := gitstore.Stage(root, []string{"planned.txt", "changed.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "changed.txt"), []byte("user stage"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := gitstore.Stage(root, []string{"changed.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := CommitAdditions(t.Context(), root, n, DefaultRules(), nil); err != nil {
		t.Fatal(err)
	}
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
	if err := CommitAdditions(t.Context(), root, n, DefaultRules(), nil); err != nil {
		t.Fatal(err)
	}
	after, _ := gitstore.Head(root)
	if before != after {
		t.Fatal("second run created another commit")
	}
}
