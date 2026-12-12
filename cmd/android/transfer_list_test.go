package main

import (
	"slices"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

func TestTransferFolderActions(t *testing.T) {
	jobs := []replica.Transfer{
		{Path: "a/p.jpg", State: "Receiving", Done: 15, Size: 30},
		{Path: "a/n/q.jpg", State: "Queued", Size: 40},
		{Path: "a/n/f.jpg", State: "Failed", Size: 10},
		{Path: "a/c.jpg", State: "Cancelled", Size: 20},
		{Path: "a/old.jpg", State: "Complete", Done: 999, Size: 999},
		{Path: "all/g.jpg", State: "Receiving"},
		{Path: "done/h.jpg", State: "Complete"},
	}
	rows := transferFolder(jobs, "", 0)
	if len(rows) != 2 || rows[0].Path != "a" || rows[0].done != 15 || rows[0].size != 100 || !rows[0].Directory {
		t.Fatal(rows)
	}
	a := rows[0]
	if !slices.Equal(a.actions(), []string{"Retry", "Cancel"}) ||
		!slices.Equal(a.targets(jobs, "Retry"), []string{"a/n/f.jpg", "a/c.jpg"}) ||
		!slices.Equal(a.targets(jobs, "Cancel"), []string{"a/p.jpg", "a/n/q.jpg"}) {
		t.Fatal(a)
	}
	rows = transferFolder(jobs, "a", 0)
	if len(rows) != 3 || rows[0].Path != "a/n" || !slices.Equal(rows[1].actions(), []string{"Retry"}) ||
		!slices.Equal(rows[2].actions(), []string{"Cancel"}) {
		t.Fatal(rows)
	}
	for i := range jobs[:4] {
		jobs[i].State = "Complete"
	}
	if len(transferFolder(jobs, "a", 0)) != 0 || len(transferFolder(jobs, "", 0)) != 1 || len(transferFolder(jobs[:5], "", 0)) != 0 {
		t.Fatal("completed jobs or empty folders still shown")
	}
}

func TestTransferFolderBrowseSort(t *testing.T) {
	jobs := []replica.Transfer{
		{Path: "a", State: "Receiving"},
		{Path: "b", State: "Queued", Modified: time.Unix(1, 0)},
		{Path: "c", State: "Failed", Modified: time.Unix(2, 0)},
		{Path: "d", State: "Cancelled", Modified: time.Unix(2, 0)},
		{Path: "z/sub/file", State: "Failed", Modified: time.Unix(3, 0)},
		{Path: "x/file", State: "Receiving"},
	}
	for mode, want := range []string{"xzabcd", "zxdcba", "zxdcba", "zxcdba"} {
		var got string
		for _, row := range transferFolder(jobs, "", mode) {
			got += row.Path
		}
		if got != want {
			t.Fatalf("sort %d got %q want %q", mode, got, want)
		}
	}
}
