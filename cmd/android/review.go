//go:build android

package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"github.com/UberDever/muh-disk/internal/replica"
)

func (p *panel) submit(r *replica.Repo) {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancelSubmit = cancel
	p.applyingSubmit.Store(false)
	p.action(func() error {
		defer cancel()
		err := r.SubmitSelectionContext(ctx, func() { p.applyingSubmit.Store(true) })
		p.completed <- func() { p.cancelSubmit = nil }
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			return nil
		}
		return err
	})
}

func (p *panel) commitRows(r *replica.Repo) {
	stage := workTile("stage-all", "Stage all", stageVisual, func() {
		ctx, cancel := context.WithCancel(context.Background())
		p.cancelStage = cancel
		p.action(func() error {
			defer cancel()
			err := r.SelectAllContext(ctx)
			p.completed <- func() { p.cancelStage = nil }
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		})
	})
	if p.cancelStage != nil {
		stage = navTile("cancel-stage", "Cancel scan", cancelVisual, p.cancelStage)
	}
	p.tiles(
		stage,
		navTile("browse", "Browse", browseVisual, func() { p.goTo("Browse"); p.showFolder("") }),
	)
	n := r.SelectionCount()
	p.label(fmt.Sprintf("%d selected · %d submitted", n, r.StagedCount()))
	if n > 0 {
		cancel := workTile("cancel-selection", "Cancel", cancelVisual, func() { p.action(r.ClearSelection) })
		if p.cancelSubmit != nil && !p.applyingSubmit.Load() {
			cancel = navTile("cancel-submit", "Cancel submit", cancelVisual, p.cancelSubmit)
		}
		p.tiles(workTile("submit", "Submit", submitVisual, func() { p.submit(r) }), cancel)
	}
	cfg := r.Config()
	p.label("Session peers")
	for _, peer := range cfg.Peers {
		id := "peer/" + peer.ID
		if p.sessionPeers[id] == nil {
			p.sessionPeers[id] = new(widget.Bool)
		}
		p.rows = append(p.rows, material.CheckBox(p.th, p.sessionPeers[id], peer.Label()).Layout)
	}
	if len(cfg.Peers) == 0 {
		p.label("No peers configured. You can commit offline.")
	}
	chosen := func() []replica.Peer {
		var peers []replica.Peer
		for _, a := range cfg.Peers {
			if v := p.sessionPeers["peer/"+a.ID]; v != nil && v.Value {
				peers = append(peers, a)
			}
		}
		return peers
	}
	p.tiles(
		workTile("commit", "Commit", commitVisual, func() {
			peers := chosen()
			p.action(func() error { return r.CommitSync(peers) })
		}),
		workTile("sync", "Sync only", syncVisual, func() {
			peers := chosen()
			p.action(func() error { return r.Sync(peers) })
		}),
	)
	if r.Conflict() {
		p.label("Git conflict")
		for _, path := range r.ConflictFiles() {
			p.label(path)
			if _, blob := r.FileType(path); blob {
				continue
			}
			if ed := p.mergeEditors[path]; ed != nil {
				p.label("Peer text · " + p.mergePeer[path])
				p.input(ed, "Merged text")
			} else {
				p.addButton("editMerge/"+path, "Edit merged note", func() {
					local, peer, e := r.NoteVersions(path)
					if e != nil {
						p.log("error", e.Error())
						return
					}
					ed := new(widget.Editor)
					ed.SetText(local)
					p.mergeEditors[path] = ed
					p.mergePeer[path] = peer
				})
			}
		}
		if len(p.mergeEditors) > 0 {
			p.label("Saving keeps your local version of the other conflicts.")
			p.addButton("resolveEdited", "Save merged notes", func() {
				ps := chosen()
				edits := map[string][]byte{}
				for k, ed := range p.mergeEditors {
					edits[k] = []byte(ed.Text())
				}
				p.mergeEditors = map[string]*widget.Editor{}
				p.action(func() error {
					if e := r.ResolveEdited(1, edits); e != nil {
						return e
					}
					return r.Sync(ps)
				})
			})
		}
		for i, title := range []string{"Keep local changes", "Use peer changes"} {
			p.addButton(title, title, func() {
				ps := chosen()
				p.mergeEditors = map[string]*widget.Editor{}
				p.action(func() error {
					if e := r.Resolve(i + 1); e != nil {
						return e
					}
					return r.Sync(ps)
				})
			})
		}
	}
}
func sizeText(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	if n >= 1024 {
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	}
	return fmt.Sprintf("%d B", n)
}
func (p *panel) showTransfers(dir string) {
	if dir == "." {
		dir = ""
	}
	p.transferDir = dir
	p.file = ""
	p.sortOptions = false
	p.names = make(map[string]*layout.List)
	p.transferRowsCache = nil
	p.list.Position = layout.Position{}
	p.win.Invalidate()
}

func (p *panel) transferRows(g G, r *replica.Repo) {
	jobs, changed, ready := r.TransferChanges(p.transferView)
	if !ready {
		g.Execute(op.InvalidateCmd{At: g.Now.Add(200 * time.Millisecond)})
		if jobs == nil {
			p.label("Reading transfer status…")
			return
		}
	}
	p.transferView = jobs
	if changed || p.transferRowsCache == nil || p.sortMode != p.transferSort {
		rows := transferFolder(jobs, p.transferDir, p.sortMode)
		p.transferSort = p.sortMode
		p.transferRowsCache = make([]layout.Widget, 0, len(rows))
		open := false
		for _, row := range rows {
			open = open || p.file == row.Path
			p.transferRowsCache = append(p.transferRowsCache, func(g G) D { return p.transferEntry(g, r, row) })
		}
		if !open {
			p.file = ""
		}
		if len(rows) == 0 {
			p.list.Position = layout.Position{}
			p.sortOptions = false
		}
	}
	if len(p.transferRowsCache) == 0 {
		if p.transferDir != "" {
			p.navButton("parent", "Parent folder", func() { p.showTransfers(filepath.Dir(p.transferDir)) })
			p.label("No pending transfers in this folder")
		} else {
			p.label("No pending transfers")
		}
		return
	}
	p.folderToolbar(p.transferDir, p.showTransfers, func() { p.transferRowsCache = nil })
	p.rows = append(p.rows, p.transferRowsCache...)
}

func (p *panel) transferEntry(g G, r *replica.Repo, row transferRow) D {
	g.Constraints.Min.Y = max(g.Dp(64), g.Sp(64))
	if p.file == row.Path {
		return p.entryActions(g, row.Path, row.actions(), func(action string) {
			jobs := p.transferView
			p.action(func() error {
				r.Control(row.targets(jobs, action), action == "Retry")
				return nil
			})
		})
	}
	button := p.click("transfer/" + row.Path)
	if button.Clicked(g) {
		if row.Directory {
			p.showTransfers(row.Path)
		} else {
			p.file = row.Path
		}
		g.Execute(op.InvalidateCmd{})
	}
	return entryBackground(g, func(g G) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(g,
			layout.Flexed(1, func(g G) D {
				return material.Clickable(g, button, func(g G) D {
					return layout.Inset{Left: 8, Right: 8}.Layout(g, func(g G) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(g,
							layout.Rigid(func(g G) D {
								if !row.Directory {
									return D{}
								}
								g.Constraints.Min.Y = 0
								return layout.Inset{Right: 6}.Layout(g, func(g G) D { return p.fileBadge(g, row.WorkFile) })
							}),
							layout.Flexed(1, func(g G) D { return p.transferProgress(g, row) }),
						)
					})
				})
			}),
			layout.Rigid(func(g G) D {
				if !row.Directory {
					return D{}
				}
				return p.iconButton(g, "batch/"+row.Path, "Folder actions", moreVisual, func() { p.file = row.Path })
			}),
		)
	})
}

func (p *panel) transferProgress(g G, row transferRow) D {
	status := row.State
	if row.Directory {
		status = fmt.Sprintf("%d pending", row.retry+row.cancel)
		if row.retry > 0 {
			status += fmt.Sprintf(" · %d to retry", row.retry)
		}
	}
	status += fmt.Sprintf(" · %s / %s", sizeText(row.done), sizeText(row.size))
	progress := float32(row.done) / float32(max(int64(1), row.size))
	return layout.W.Layout(g, func(g G) D {
		g.Constraints.Min.X = g.Constraints.Max.X
		return layout.Flex{Axis: layout.Vertical}.Layout(g,
			layout.Rigid(func(g G) D { return p.scrollName(g, "job/"+row.Path, filepath.Base(row.Path)) }),
			layout.Rigid(material.Body2(p.th, status).Layout),
			layout.Rigid(material.ProgressBar(p.th, progress).Layout),
		)
	})
}

func (p *panel) entryActions(g G, path string, actions []string, apply func(string)) D {
	g.Constraints.Min.Y = max(g.Constraints.Min.Y, g.Dp(48), g.Sp(48))
	children := make([]layout.FlexChild, 0, len(actions)+1)
	for _, action := range append(actions, "OK") {
		children = append(children, layout.Flexed(1, func(g G) D {
			if p.busy && action != "OK" {
				g = g.Disabled()
			}
			button := p.click("action/" + path + "/" + action)
			if button.Clicked(g) && g.Enabled() {
				p.file = ""
				if action != "OK" {
					apply(action)
				}
				g.Execute(op.InvalidateCmd{})
			}
			style := material.ButtonLayout(p.th, button)
			style.CornerRadius = 0
			style.Background = stageVisual.background
			switch action {
			case "Cancel", "Remove", "Discard", "Unstage":
				style.Background = cancelVisual.background
			case "OK":
				style.Background = rgb(0x34434a)
			}
			return style.Layout(g, func(g G) D {
				return layout.Center.Layout(g, material.Body2(p.th, action).Layout)
			})
		}))
	}
	return layout.Flex{}.Layout(g, children...)
}
