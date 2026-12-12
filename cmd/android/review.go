//go:build android

package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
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
	if changed {
		p.transferRowsCache = nil
		p.transferKeys = nil
	}
	if len(jobs) == 0 {
		p.label("No blob transfers")
		return
	}
	if p.transferKeys == nil {
		for _, j := range jobs {
			p.transferKeys = append(p.transferKeys, j.Path)
		}
	}
	keys := p.transferKeys
	p.controls("job/", keys, []string{"path", "size", "progress"}, []string{"none", "state"})
	var actions []tile
	for _, a := range []string{"Retry", "Cancel"} {
		style := cancelVisual
		if a == "Retry" {
			style = refreshVisual
		}
		actions = append(actions, workTile("jobAction"+a, a, style, func() {
			paths := p.selected("job/")
			p.action(func() error { r.Control(paths, a == "Retry"); return nil })
		}))
	}
	p.tiles(actions...)
	if p.transferRowsCache != nil && p.sortMode == p.transferSort && p.groupMode == p.transferGroup {
		p.rows = append(p.rows, p.transferRowsCache...)
		return
	}
	p.transferSort, p.transferGroup = p.sortMode, p.groupMode
	first := len(p.rows)
	sort.Slice(jobs, func(i, j int) bool {
		a, b := jobs[i], jobs[j]
		if p.groupMode == 1 && a.State != b.State {
			return a.State < b.State
		}
		if p.sortMode == 1 && a.Size != b.Size {
			return a.Size > b.Size
		}
		if p.sortMode == 2 && fraction(a) != fraction(b) {
			return fraction(a) > fraction(b)
		}
		return a.Path < b.Path
	})
	last := ""
	for _, j := range jobs {
		if p.groupMode == 1 && j.State != last {
			last = j.State
			p.label(last)
		}
		id := "job/" + j.Path
		if p.selects[id] == nil {
			p.selects[id] = new(widget.Bool)
		}
		p.rows = append(p.rows, func(g G) D { return p.transferEntry(g, r, j, p.selects[id]) })
	}
	p.transferRowsCache = append([]layout.Widget(nil), p.rows[first:]...)
}

func (p *panel) transferEntry(g G, r *replica.Repo, j replica.Transfer, selected *widget.Bool) D {
	g.Constraints.Min.Y = max(g.Dp(64), g.Sp(64))
	if p.file == j.Path {
		var actions []string
		switch j.State {
		case "Queued", "Receiving":
			actions = []string{"Cancel"}
		case "Failed", "Cancelled":
			actions = []string{"Retry"}
		}
		return p.entryActions(g, j.Path, actions, func(action string) {
			p.action(func() error {
				r.Control([]string{j.Path}, action == "Retry")
				return nil
			})
		})
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(g,
		layout.Rigid(func(g G) D {
			g.Constraints.Min.Y = 0
			return material.CheckBox(p.th, selected, "").Layout(g)
		}),
		layout.Flexed(1, func(g G) D {
			button := p.click("transfer/" + j.Path)
			if button.Clicked(g) {
				p.file = j.Path
				g.Execute(op.InvalidateCmd{})
			}
			return material.Clickable(g, button, func(g G) D {
				return layout.W.Layout(g, func(g G) D {
					g.Constraints.Min.X = g.Constraints.Max.X
					status := fmt.Sprintf("%s · %s / %s", j.State, sizeText(j.Done), sizeText(j.Size))
					return layout.Flex{Axis: layout.Vertical}.Layout(g,
						layout.Rigid(func(g G) D { return p.scrollName(g, "job/"+j.Path, j.Path) }),
						layout.Rigid(material.Body2(p.th, status).Layout),
						layout.Rigid(material.ProgressBar(p.th, fraction(j)).Layout),
					)
				})
			})
		}),
	)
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

func fraction(j replica.Transfer) float32 {
	if j.State == "Complete" {
		return 1
	}
	return float32(j.Done) / float32(max(int64(1), j.Size))
}
