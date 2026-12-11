//go:build android

package main

import (
	"fmt"
	"sort"
	"time"

	"gioui.org/op"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"github.com/UberDever/muh-disk/internal/replica"
)

func (p *panel) commitRows(r *replica.Repo) {
	p.tiles(
		workTile("stage-all", "Stage", stageVisual, func() { p.action(r.SelectAll) }),
		navTile("browse", "Browse", browseVisual, func() { p.goTo("Browse"); p.showFolder("") }),
	)
	n := r.SelectionCount()
	p.label(fmt.Sprintf("%d selected · %d submitted", n, r.StagedCount()))
	if n > 0 {
		p.tiles(
			workTile("submit", "Submit", submitVisual, func() { p.action(r.SubmitSelection) }),
			workTile("cancel-selection", "Cancel", cancelVisual, func() { p.action(r.ClearSelection) }),
		)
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
	if jobs, ok := r.TryTransfers(); ok {
		p.transferView = jobs
	} else {
		g.Execute(op.InvalidateCmd{At: g.Now.Add(200 * time.Millisecond)})
		if p.transferView == nil {
			p.label("Reading transfer status…")
			return
		}
	}
	jobs := p.transferView
	if len(jobs) == 0 {
		p.label("No blob transfers")
		return
	}
	var keys []string
	for _, j := range jobs {
		keys = append(keys, j.Path)
	}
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
	sort.SliceStable(jobs, func(i, j int) bool {
		a, b := jobs[i], jobs[j]
		if p.groupMode == 1 && a.State != b.State {
			return a.State < b.State
		}
		if p.sortMode == 1 && a.Size != b.Size {
			return a.Size > b.Size
		}
		if p.sortMode == 2 {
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
		p.check("job/"+j.Path, fmt.Sprintf("%s · %s · %s / %s", j.Path, j.State, sizeText(j.Done), sizeText(j.Size)))
		p.rows = append(p.rows, material.ProgressBar(p.th, fraction(j)).Layout)
	}
}
func fraction(j replica.Transfer) float32 {
	if j.State == "Complete" {
		return 1
	}
	return float32(j.Done) / float32(max(int64(1), j.Size))
}
