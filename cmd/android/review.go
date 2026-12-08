//go:build android

package main

import (
	"errors"
	"fmt"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gioui.org/x/explorer"
	"github.com/UberDever/muh-disk/internal/replica"
	"mime"
	"sort"
	"strings"
)

func (p *panel) commitRows(r *replica.Repo) {
	p.reviewRefresh()
	cfg := r.Config()
	p.label("Session peers")
	for _, peer := range cfg.Peers {
		p.check("peer/"+peer.ID, peer.Name+" · "+peer.Address)
	}
	if len(cfg.Peers) == 0 {
		p.label("No peers configured. You can commit offline.")
	}
	chosen := func() []replica.Peer {
		var peers []replica.Peer
		for _, a := range cfg.Peers {
			if v := p.selects["peer/"+a.ID]; v != nil && v.Value {
				peers = append(peers, a)
			}
		}
		return peers
	}
	p.addButton("commit", "Commit staged files + sync", func() { ps := chosen(); p.action(func() error { return r.CommitSync(ps) }) })
	p.addButton("sync", "Sync selected peers", func() { ps := chosen(); p.action(func() error { return r.Sync(ps) }) })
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
	p.label("Add a file")
	p.input(&p.filePath, "Repository path · e.g. photos/sea.jpg")
	p.addButton("import", "Choose file to import", func() {
		path := strings.TrimSpace(p.filePath.Text())
		if path == "" {
			p.log("error", "Enter the destination path before choosing a file")
			return
		}
		p.action(func() error {
			if err := mime.AddExtensionType(".muh-any", "*/*"); err != nil {
				return err
			}
			f, e := p.picker.ChooseFile(".muh-any")
			if errors.Is(e, explorer.ErrUserDecline) {
				return nil
			}
			if e != nil {
				return e
			}
			defer f.Close()
			return r.Add(path, f)
		})
	})
	p.input(&p.note, "Note text")
	p.addButton("note", "Add note to review", func() {
		path := strings.TrimSpace(p.filePath.Text())
		text := p.note.Text()
		_, blob := replica.FileType(path)
		if blob {
			p.log("error", "Use a note path such as notes/day.md")
			return
		}
		p.action(func() error { return r.Add(path, strings.NewReader(text)) })
	})
	p.label("Files")
	files := append([]replica.File(nil), p.review...)
	var keys []string
	for _, f := range files {
		keys = append(keys, f.Path)
	}
	p.controls("file/", keys, []string{"path", "size", "state"}, []string{"none", "kind", "state"})
	group := func(f replica.File) string {
		switch p.groupMode {
		case 1:
			return f.Kind
		case 2:
			return f.State
		}
		return ""
	}
	sort.SliceStable(files, func(i, j int) bool {
		a, b := files[i], files[j]
		if group(a) != group(b) {
			return group(a) < group(b)
		}
		if p.sortMode == 1 && a.Size != b.Size {
			return a.Size > b.Size
		}
		if p.sortMode == 2 && a.State != b.State {
			return a.State < b.State
		}
		return a.Path < b.Path
	})
	for _, action := range []string{"Stage", "Discard", "Git remove"} {
		p.addButton("fileAction"+action, action, func() {
			paths := p.selected("file/")
			if len(paths) == 0 {
				p.log("waiting", "Select files first")
				return
			}
			if action == "Discard" {
				p.confirm = "discard"
				return
			}
			p.action(func() error { return r.Mark(paths, action) })
		})
	}
	if p.confirm == "discard" {
		p.addButton("discardok", "Confirm discard of selected drafts", func() {
			paths := p.selected("file/")
			p.confirm = ""
			p.action(func() error { return r.Mark(paths, "Discard") })
		})
	}
	p.addButton("export", "Save selected file to device", func() {
		paths := p.selected("file/")
		if len(paths) != 1 {
			p.log("waiting", "Select one file to save")
			return
		}
		name := paths[0]
		p.action(func() error {
			w, e := p.picker.CreateFile(name)
			if e != nil {
				return e
			}
			e = r.Read(name, w)
			end := w.Close()
			return errors.Join(e, end)
		})
	})
	last := ""
	for _, f := range files {
		if h := group(f); h != last {
			p.label(h)
			last = h
		}
		p.check("file/"+f.Path, fmt.Sprintf("%s · %s · %s · %s", f.Path, f.Kind, f.State, sizeText(f.Size)))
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
func (p *panel) transferRows(r *replica.Repo) {
	jobs := r.Transfers()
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
		p.addButton("jobAction"+a, a, func() { r.Control(p.selected("job/"), a == "Retry") })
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
