package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/UberDever/muh-disk/native/catalog"
)

var ErrOnlyStage = errors.New("the staged copy may be the only delivery copy")

// FilterStages is shared by the CLI and the Android repository screen.
func FilterStages(files []LocalFile, all bool, filter string) []LocalFile {
	filter = strings.ToLower(filter)
	var rows []LocalFile
	for _, f := range files {
		if (all || f.Retained()) && strings.Contains(strings.ToLower(f.Path), filter) {
			rows = append(rows, f)
		}
	}
	slices.SortFunc(rows, func(a, b LocalFile) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), a.StagedAt.Compare(b.StagedAt), strings.Compare(a.CID, b.CID))
	})
	return rows
}

func (e *Engine) stageList(args []string) (string, error) {
	var filter string
	var all bool
	for len(args) > 0 {
		switch {
		case args[0] == "--all":
			all = true
		case args[0] == "--filter" && len(args) >= 2:
			filter, args = args[1], args[1:]
		default:
			return "", errors.New("use stage list [--all] [--filter TEXT]")
		}
		args = args[1:]
	}
	files, err := catalog.LocalFiles(e.root)
	if err != nil {
		return "", err
	}
	var rows []string
	for _, f := range FilterStages(files, all, filter) {
		rows = append(rows, fmt.Sprintf("%s\t%s\t%s", f.StageStatus(), f.Path, f.CID))
	}
	if len(rows) == 0 {
		return "No matching stages.", nil
	}
	return strings.Join(rows, "\n"), nil
}

// removeStagesByPath runs under the engine lock. A path selects all its
// staged versions. Check every selector before changing any claim.
func (e *Engine) removeStagesByPath(ctx context.Context, args []string) (string, error) {
	force := len(args) > 0 && args[0] == "--force"
	if force {
		args = args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return "", errors.New("specify at least one staged path")
	}
	files, err := catalog.LocalFiles(e.root)
	if err != nil {
		return "", err
	}
	paths := make(map[string]bool, len(args))
	for _, path := range args {
		paths[strings.TrimPrefix(path, "./")] = false
	}
	var selected []LocalFile
	for _, f := range files {
		if _, ok := paths[f.Path]; ok {
			paths[f.Path] = true
			if f.Retained() {
				selected = append(selected, f)
			}
		}
	}
	for _, path := range args {
		if !paths[strings.TrimPrefix(path, "./")] {
			return "", fmt.Errorf("no stage for %q", path)
		}
	}
	msg, err := e.removeStages(ctx, files, selected, force)
	if errors.Is(err, ErrOnlyStage) {
		return msg, fmt.Errorf("%w; use --force to discard it", err)
	}
	return msg, err
}

// RemoveStages applies only to the versions selected in an Android review.
func (e *Engine) RemoveStages(ctx context.Context, selected []LocalFile, force bool) (string, error) {
	if err := e.commandReady(ctx); err != nil {
		return "", err
	}
	if err := e.lock(ctx); err != nil {
		return "", err
	}
	defer e.unlock()
	if e.view().Detached {
		return "", ErrDetached
	}
	files, err := catalog.LocalFiles(e.root)
	if err != nil {
		return "", err
	}
	return e.removeStages(ctx, files, selected, force)
}

func (e *Engine) removeStages(ctx context.Context, files, selected []LocalFile, force bool) (string, error) {
	receipts, err := catalog.Receipts(e.root)
	if err != nil {
		return "", err
	}
	acked := map[catalog.Blob]bool{}
	for _, r := range receipts {
		if r.Device != e.node.ID() {
			acked[r.Blob] = true
		}
	}
	current := make(map[catalog.Blob]int, len(files))
	for i, f := range files {
		current[f.Blob] = i
	}
	var retire []int
	for _, f := range selected {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		i, ok := current[f.Blob]
		if !ok || !files[i].StagedAt.Equal(f.StagedAt) || files[i].Expiring {
			return "", fmt.Errorf("stage changed for %q; refresh and try again", f.Path)
		}
		if !files[i].Retained() {
			continue
		}
		if !force && !acked[f.Blob] {
			ok, err := catalog.HasWorktreeCopy(ctx, e.root, f.Blob)
			if err != nil {
				return "", err
			}
			if !ok {
				return "", fmt.Errorf("%q: %w", f.Path, ErrOnlyStage)
			}
		}
		retire = append(retire, i)
	}
	for _, i := range retire {
		if err := catalog.MarkStageRemoved(e.root, files[i]); err != nil {
			return "", err
		}
		files[i].StageRemoved = true
	}
	// The same cleanup as an ACK preserves shared CIDs and pending journals.
	// Retrying also finishes an unlink interrupted after the checkpoint.
	if err := e.releaseStages(ctx, files, acked); err != nil {
		return "", err
	}
	switch len(retire) {
	case 0:
		return "No staged copies to remove.", nil
	case 1:
		return "Removed 1 staged copy.", nil
	default:
		return fmt.Sprintf("Removed %d staged copies.", len(retire)), nil
	}
}
