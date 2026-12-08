//go:build android

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gioui.org/layout"
	"github.com/UberDever/muh-disk/internal/replica"
)

func (p *panel) chooseFolder(root, name string) {
	p.attachRoot = root
	value := p.volume + "/"
	if root != "" {
		var c replica.Config
		if b, err := os.ReadFile(filepath.Join(root, "repo.json")); err == nil {
			_ = json.Unmarshal(b, &c)
		}
		if c.Folder != "" {
			value = c.Folder
		} else if filepath.Base(name) == name && name != ".." {
			value = filepath.Join(p.volume, name)
		}
	}
	p.folder.SetText(value)
	p.goTo("Choose folder")
}

func (p *panel) attachFolder() {
	folder := strings.TrimSpace(p.folder.Text())
	if !filepath.IsAbs(folder) {
		folder = filepath.Join(p.volume, folder)
	}
	folder = filepath.Clean(folder)
	rel, err := filepath.Rel(p.volume, folder)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		p.log("error", "Choose a folder inside "+p.volume)
		return
	}
	for _, part := range strings.Split(rel, "/") {
		if strings.EqualFold(part, ".muh-disk") || strings.EqualFold(part, ".git") {
			p.log("error", "Choose a working folder")
			return
		}
	}
	for dir := filepath.Dir(folder); dir != p.volume; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".muh-disk")); err == nil {
			p.log("error", "This folder is inside another repository")
			return
		}
	}
	for root, r := range p.repos {
		if folder == r.Folder {
			p.current = p.repos[root]
			p.goTo("Repository")
			return
		}
		if strings.HasPrefix(r.Folder, folder+"/") {
			p.log("error", "This folder contains another repository")
			return
		}
	}
	state := p.attachRoot
	// Opening a detached folder by name reuses its device identity.
	for k := range p.detached {
		var cfg replica.Config
		if b, err := os.ReadFile(filepath.Join(k, "repo.json")); err == nil && json.Unmarshal(b, &cfg) == nil && cfg.Folder == folder {
			if state != "" && state != k {
				p.log("error", "This folder already has a replica")
				return
			}
			state = k
		}
	}
	if state == "" {
		state = filepath.Join(p.root, replica.RandomID())
	}
	p.action(func() error {
		repo, err := replica.OpenFolder(state, folder, p.journal)
		if err != nil {
			return err
		}
		if err = os.Remove(filepath.Join(state, "detached")); err != nil && !os.IsNotExist(err) {
			repo.Close()
			return err
		}
		p.completed <- func() { delete(p.detached, state); p.repos[state] = repo; p.current = repo; p.goTo("Repository") }
		return nil
	})
}

func (p *panel) showFolder(dir string) {
	if dir == "." {
		dir = ""
	}
	p.browseDir = dir
	p.file = ""
	p.confirm = ""
	p.browseRows = nil
	p.refresh = true
	p.list.Position = layout.Position{}
	p.win.Invalidate()
}

func (p *panel) browser(r *replica.Repo) {
	rev := r.Revision()
	if !p.busy && (p.refresh || p.seenRevision != rev) {
		p.refresh = false
		p.seenRevision = rev
		p.browseSeq++
		seq, dir := p.browseSeq, p.browseDir
		go func() {
			items, err := r.Browse(dir)
			p.completed <- func() {
				if seq != p.browseSeq || p.page != "Browse" || p.browseDir != dir {
					return
				}
				if err != nil {
					p.log("error", err.Error())
					return
				}
				p.browseRows = items
			}
			p.win.Invalidate()
		}()
	}
	if p.file != "" {
		for _, f := range p.browseRows {
			if f.Path == p.file {
				p.itemMenu(r, f)
				return
			}
		}
		p.file = ""
	}
	p.label("/" + p.browseDir)
	if p.browseDir != "" {
		p.addButton("parent", "..", func() { p.showFolder(filepath.Dir(p.browseDir)) })
	}
	for _, f := range p.browseRows {
		name := filepath.Base(f.Path)
		if f.Directory {
			p.rows = append(p.rows, func(g G) D {
				id := "dir/" + f.Path
				return layout.Flex{Alignment: layout.Middle}.Layout(g, layout.Flexed(1, func(g G) D {
					return p.button(g, id, name+"/", func() {
						history := p.click(id).History()
						if len(history) > 0 {
							press := history[len(history)-1]
							if !press.Cancelled && press.End.Sub(press.Start) >= 500*time.Millisecond {
								p.folderMenu(r, f.Path)
								return
							}
						}
						p.showFolder(f.Path)
					})
				}), layout.Rigid(func(g G) D { return p.button(g, "menu/"+f.Path, "…", func() { p.folderMenu(r, f.Path) }) }))
			})
			continue
		}
		p.addButton("file/"+f.Path, name+" · "+f.State, func() { p.file = f.Path; p.confirm = ""; p.list.Position = layout.Position{} })
	}
	p.addButton("refresh-tree", "Refresh", func() { p.refresh = true })
}

func (p *panel) folderMenu(r *replica.Repo, dir string) {
	p.file = dir
	p.confirm = ""
	p.folderFiles = nil
	p.list.Position = layout.Position{}
	p.action(func() error {
		rows, err := r.FolderFiles(dir)
		p.completed <- func() {
			if p.file == dir && p.current == r {
				p.folderFiles = rows
			}
		}
		return err
	})
}

func (p *panel) itemMenu(r *replica.Repo, f replica.WorkFile) {
	p.label(f.Path)
	files := []replica.WorkFile{f}
	if f.Directory {
		files = p.folderFiles
	} else {
		p.label(f.State)
	}
	for _, action := range []string{"Add", "Remove", "Restore", "Unstage", "Delete"} {
		var paths []string
		for _, item := range files {
			if slices.Contains(item.Actions(), action) {
				paths = append(paths, item.Path)
			}
		}
		if len(paths) == 0 {
			continue
		}
		label := action
		if f.Directory {
			label = fmt.Sprintf("%s · %d files", action, len(paths))
		}
		run := func() {
			p.file = ""
			p.confirm = ""
			p.action(func() error {
				for i, path := range paths {
					if err := r.FileAction(path, action); err != nil {
						return fmt.Errorf("%s stopped at %s (%d completed): %w", action, path, i, err)
					}
				}
				return nil
			})
		}
		p.addButton("action/"+action, label, func() {
			if action == "Delete" {
				p.confirm = "delete"
				return
			}
			run()
		})
		if action == "Delete" && p.confirm == "delete" {
			p.label(fmt.Sprintf("Delete %d file(s) from this device?", len(paths)))
			p.addButton("confirm-delete", "Confirm delete", run)
			p.addButton("cancel-delete", "Cancel", func() { p.confirm = "" })
		}
	}
}
