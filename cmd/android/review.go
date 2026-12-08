//go:build android

package main

import (
	"fmt"
	"gioui.org/op"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"github.com/UberDever/muh-disk/internal/replica"
	"sort"
	"time"
)

func (p *panel) commitRows(r *replica.Repo) {
	p.addButton("stage-all", "Stage all", func() { p.action(r.StageAll) })
	p.navButton("browse", "Browse", func() { p.goTo("Browse"); p.showFolder("") })
	p.label(fmt.Sprintf("%d staged", r.StagedCount()))
	cfg := r.Config()
	p.label("Session peers")
	for _, peer := range cfg.Peers {
		id := "peer/" + peer.ID
		if p.sessionPeers[id] == nil {
			p.sessionPeers[id] = new(widget.Bool)
		}
		p.rows = append(p.rows, material.CheckBox(p.th, p.sessionPeers[id], peer.Name+" · "+peer.Address).Layout)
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
	p.addButton("commit", "Commit staged files + sync", func() { ps := chosen(); p.syncAction(r, "Committing…", func() error { return r.CommitSync(ps) }) })
	p.addButton("sync", "Sync selected peers", func() { ps := chosen(); p.syncAction(r, "Checking peer HEADs…", func() error { return r.Sync(ps) }) })
	if status := p.syncStatus[r]; status != "" {
		p.label(status)
	}
	if r.Conflict() {
		p.label("Git conflict")
		for _, path := range r.ConflictFiles() {
			p.label(path)
			if _, blob := replica.FileType(path); blob {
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
			p.addButton("resolveEdited", "Save edited notes and keep other conflicts local", func() {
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
func (p *panel) syncAction(r *replica.Repo, status string, work func() error) {
	p.syncStatus[r] = status
	p.action(func() error {
		err := work()
		status := "Git sync complete"
		if head, _ := r.Heads(); head != "" {
			status += fmt.Sprintf(" · %.8s", head)
		}
		if err != nil {
			status = "Sync stopped · " + err.Error()
		}
		p.completed <- func() { p.syncStatus[r] = status }
		return err
	})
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
	for _, a := range []string{"Retry", "Cancel"} {
		p.addButton("jobAction"+a, a, func() {
			paths := p.selected("job/")
			p.action(func() error { r.Control(paths, a == "Retry"); return nil })
		})
	}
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
		if j.Error != "" {
			p.label(j.Error)
		}
	}
}
func fraction(j replica.Transfer) float32 {
	if j.State == "Complete" {
		return 1
	}
	return float32(j.Done) / float32(max(int64(1), j.Size))
}
