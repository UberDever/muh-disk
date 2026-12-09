//go:build android

package main

import (
	"errors"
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
		c := p.detached[root]
		if c.Folder != "" {
			value = c.Folder
		} else if filepath.Base(name) == name && name != ".." {
			value = filepath.Join(p.volume, name)
		}
	}
	p.folder.SetText(value)
	p.goTo("Choose folder")
}

func (p *panel) chosenFolder() string {
	folder := strings.TrimSpace(p.folder.Text())
	if !filepath.IsAbs(folder) {
		folder = filepath.Join(p.volume, folder)
	}
	return filepath.Clean(folder)
}

func (p *panel) attachFolder() {
	folder := p.chosenFolder()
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
	for _, r := range p.repos {
		if strings.HasPrefix(r.Folder, folder+"/") {
			p.log("error", "This folder contains another repository")
			return
		}
	}
	dir, selected := p.root, p.attachRoot
	p.action(func() error {
		repo, err := deviceRepos.attach(dir, selected, folder, p.journal)
		if err != nil {
			return err
		}
		p.completed <- func() {
			delete(p.detached, repo.Root)
			p.repos[repo.Root] = repo
			p.current = repo
			p.goTo("Repository")
		}
		return errors.Join(updateArchiveJob(), updateSyncJob())
	})
}

func (p *panel) forgetRows(root string, cfg replica.Config) {
	id := "forget/" + root
	if p.confirm != id {
		p.addButton(id, "Forget "+cfg.Name, func() { p.confirm = id })
		return
	}
	target := cfg.Folder
	if target == "" {
		target = cfg.Name
	}
	p.label("Remove " + target + " from this device’s repository list? The files stay on disk.")
	p.addButton("confirm/"+id, "Confirm forget", func() {
		catalog := p.root
		p.action(func() error {
			if err := deviceRepos.forget(catalog, root); err != nil {
				return err
			}
			p.journal.Add(root, "result", "Removed "+cfg.Name+" from the repository list")
			p.completed <- func() {
				delete(p.detached, root)
				p.confirm = ""
				if p.attachRoot == root {
					p.attachRoot = ""
				}
				if p.page == "Choose folder" {
					p.goTo("Repositories")
				}
			}
			return errors.Join(updateArchiveJob(), updateSyncJob())
		})
	})
	p.addButton("cancel/"+id, "Cancel", func() { p.confirm = "" })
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
	if p.refresh || p.seenRevision != rev {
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
	p.folderContents = nil
	p.list.Position = layout.Position{}
	p.action(func() error {
		contents, err := r.FolderContents(dir)
		p.completed <- func() {
			if p.file == dir && p.current == r {
				p.folderContents = contents
			}
		}
		return err
	})
}

func (p *panel) itemMenu(r *replica.Repo, f replica.WorkFile) {
	p.label(f.Path)
	files := []replica.WorkFile{f}
	var folder *replica.FolderContents
	if f.Directory {
		folder = p.folderContents
		if folder == nil {
			return
		}
		files = folder.Files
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
		emptyFolder := folder != nil && action == "Delete" && len(files) == 0
		if len(paths) == 0 && !emptyFolder {
			continue
		}
		removesFiles := action == "Delete" || action == "Remove"
		count := fmt.Sprintf("%d files", len(paths))
		if len(paths) == 1 {
			count = "1 file"
		}
		label := action
		if emptyFolder {
			label = "Delete empty folder"
		} else if f.Directory {
			label = action + " · " + count
		}
		run := func() {
			p.file = ""
			p.confirm = ""
			p.action(func() error {
				if action == "Remove" {
					if err := r.RemoveTracked(paths); err != nil {
						return err
					}
				} else {
					for i, path := range paths {
						if err := r.FileAction(path, action); err != nil {
							return fmt.Errorf("%s stopped at %s (%d completed): %w", action, path, i, err)
						}
					}
				}
				if removesFiles && folder != nil {
					if err := r.DeleteEmptyFolders(folder); err != nil {
						return err
					}
				}
				message := action + " · " + f.Path
				if f.Directory {
					message += " · " + count
				}
				p.journal.Add(r.Root, "result", message)
				return nil
			})
		}
		p.addButton("action/"+action, label, func() {
			if removesFiles {
				p.confirm = action
				return
			}
			run()
		})
		if removesFiles && p.confirm == action {
			switch {
			case emptyFolder:
				p.label("Delete this folder and its empty subfolders?")
			case action == "Remove":
				p.label("Remove " + count + " from this device and stage the removal in Git?")
			default:
				p.label("Delete " + count + " from this device?")
			}
			p.addButton("confirm/"+action, "Confirm "+strings.ToLower(action), run)
			p.addButton("cancel/"+action, "Cancel", func() { p.confirm = "" })
		}
	}
}
