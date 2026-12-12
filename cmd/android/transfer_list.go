package main

import (
	"slices"
	"strings"

	"github.com/UberDever/muh-disk/internal/replica"
)

// Browse and Transfers use the same order within each folder. A missing
// local timestamp sorts after real dates, then the path breaks ties.
func compareFiles(a, b replica.WorkFile, mode int) int {
	if a.Directory != b.Directory {
		if a.Directory {
			return -1
		}
		return 1
	}
	switch mode {
	case 1:
		return strings.Compare(b.Path, a.Path)
	case 2:
		if a.State != b.State {
			return strings.Compare(a.State, b.State)
		}
	case 3:
		if order := b.Modified.Compare(a.Modified); order != 0 {
			return order
		}
	}
	return strings.Compare(a.Path, b.Path)
}

type transferRow struct {
	replica.WorkFile
	done, size    int64
	retry, cancel int
}

func (row transferRow) actions() []string {
	var actions []string
	if row.retry > 0 {
		actions = append(actions, "Retry")
	}
	if row.cancel > 0 {
		actions = append(actions, "Cancel")
	}
	return actions
}

func transferAction(state string) string {
	switch state {
	case "Failed", "Cancelled":
		return "Retry"
	case "Receiving", "Queued":
		return "Cancel"
	}
	return ""
}

func (row transferRow) targets(jobs []replica.Transfer, action string) []string {
	if !row.Directory {
		return []string{row.Path}
	}
	var paths []string
	prefix := row.Path + "/"
	for _, job := range jobs {
		if strings.HasPrefix(job.Path, prefix) && transferAction(job.State) == action {
			paths = append(paths, job.Path)
		}
	}
	return paths
}

// Project one level from the transfer snapshot. Never scan the work tree
// or consult Git on the UI thread, including for folder actions.
func transferFolder(jobs []replica.Transfer, dir string, mode int) []transferRow {
	prefix := dir
	if dir != "" {
		prefix += "/"
	}
	folders := make(map[string]int)
	var rows []transferRow
	for _, j := range jobs {
		if j.State == "Complete" || !strings.HasPrefix(j.Path, prefix) {
			continue
		}
		name, _, folder := strings.Cut(j.Path[len(prefix):], "/")
		i := len(rows)
		if folder {
			if idx, found := folders[name]; found {
				i = idx
			} else {
				folders[name] = i
				rows = append(rows, transferRow{WorkFile: replica.WorkFile{Path: prefix + name, Directory: true}})
			}
		} else {
			rows = append(rows, transferRow{WorkFile: replica.WorkFile{Path: j.Path, State: j.State}})
		}
		row := &rows[i]
		row.done += j.Done
		row.size += j.Size
		if j.Modified.After(row.Modified) {
			row.Modified = j.Modified
		}
		switch transferAction(j.State) {
		case "Retry":
			row.retry++
		case "Cancel":
			row.cancel++
		}
		if folder && (row.State == "" || j.State == "Failed" || (row.State != "Failed" && j.State < row.State)) {
			row.State = j.State
		}
	}
	slices.SortFunc(rows, func(a, b transferRow) int { return compareFiles(a.WorkFile, b.WorkFile, mode) })
	return rows
}
