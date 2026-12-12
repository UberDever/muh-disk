//go:build android

package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget/material"

	"github.com/UberDever/muh-disk/internal/replica"
)

func (p *panel) chooseFolder(create bool, root, name string) {
	p.incoming = nil
	p.creating = create
	if create {
		p.mimeRules.SetText(replica.DefaultMIMERules)
	}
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
	share := p.incoming
	ids := p.selected("share/")
	var rules []string
	if p.creating {
		rules = []string{p.mimeRules.Text()}
	}
	p.action(func() error {
		repo, err := deviceRepos.attachShare(dir, selected, folder, p.journal, share, rules...)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := repo.Share(id, true); err != nil {
				p.journal.AddError(repo.Root, err)
			}
		}
		p.completed <- func() {
			p.incoming = nil
			delete(p.detached, repo.Root)
			p.repos[repo.Root] = repo
			p.current = repo
			p.goTo("Repository")
		}
		err = errors.Join(updateArchiveJob(), updateSyncJob())
		if share != nil {
			if syncErr := repo.Sync(repo.Config().Peers); syncErr != nil {
				p.journal.AddError(repo.Root, syncErr)
			}
		}
		return err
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
			p.journal.Add("", "result", "Removed "+cfg.Name+" from the repository list")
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

func (p *panel) stopBrowse() {
	p.browseSeq++
	if p.cancelBrowse != nil {
		p.cancelBrowse()
		p.cancelBrowse = nil
	}
}

func (p *panel) showFolder(dir string) {
	p.stopBrowse()
	if dir == "." {
		dir = ""
	}
	p.closeFolderMenu()
	p.browseDir = dir
	p.names = make(map[string]*layout.List)
	p.sortOptions = false
	p.file = ""
	p.confirm = ""
	p.browseRows = nil
	p.browseLoading, p.browseFailed = false, false
	p.refresh = true
	p.list.Position = layout.Position{}
	p.win.Invalidate()
}

func (p *panel) browser(r *replica.Repo) {
	rev := r.Revision()
	if !p.browseLoading && (p.refresh || p.seenRevision != rev) {
		p.browseLoading, p.browseFailed = true, false
		p.refresh = false
		p.seenRevision = rev
		p.stopBrowse()
		seq, dir := p.browseSeq, p.browseDir
		ctx, cancel := context.WithCancel(context.Background())
		p.cancelBrowse = cancel
		go func() {
			post := func(apply func()) {
				select {
				case <-ctx.Done():
				case p.completed <- func() {
					if seq != p.browseSeq || p.page != "Browse" || p.browseDir != dir {
						return
					}
					if rev != r.Revision() {
						p.browseLoading = false
						p.refresh = true
						p.stopBrowse()
						return
					}
					apply()
				}:
					p.win.Invalidate()
				}
			}
			preview := func(rows []replica.WorkFile) {
				post(func() { p.browseRows = rows; p.sortFiles() })
			}
			update := func(batch []replica.WorkFile) {
				post(func() {
					changed := make(map[string]replica.WorkFile, len(batch))
					for _, f := range batch {
						changed[f.Path] = f
					}
					for i, f := range p.browseRows {
						if value, ok := changed[f.Path]; ok {
							p.browseRows[i] = value
						}
					}
				})
			}
			items, err := r.BrowseContext(ctx, dir, preview, update)
			post(func() {
				p.browseLoading = false
				if err != nil {
					p.browseFailed = true
					p.log("error", "Browse /"+dir+" · "+err.Error())
					return
				}
				p.browseRows = items
				p.sortFiles()
			})
		}()
	}
	p.browseToolbar()
	if len(p.browseRows) == 0 {
		switch {
		case p.browseLoading:
			p.label("Loading folder…")
		case p.browseFailed:
			p.label("Could not load folder. See Events and tap Refresh to retry.")
		default:
			p.label("This folder is empty.")
		}
	}
	for _, file := range p.browseRows {
		p.rows = append(p.rows, func(g G) D { return p.fileTile(g, r, file) })
	}
}

func (p *panel) sortFiles() {
	slices.SortStableFunc(p.browseRows, func(a, b replica.WorkFile) int {
		if a.Directory != b.Directory {
			if a.Directory {
				return -1
			}
			return 1
		}
		if p.sortMode == 2 && a.State != b.State {
			return strings.Compare(a.State, b.State)
		}
		if p.sortMode == 3 {
			if order := b.Modified.Compare(a.Modified); order != 0 {
				return order
			}
		}
		order := strings.Compare(a.Path, b.Path)
		if p.sortMode == 1 {
			return -order
		}
		return order
	})
}

func (p *panel) browseToolbar() {
	p.rows = append(p.rows, func(g G) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(g,
			layout.Flexed(1, func(g G) D { return p.scrollName(g, "path", "/"+p.browseDir) }),
			layout.Rigid(func(g G) D {
				return p.iconButton(g, "refresh-tree", "Refresh", refreshVisual, func() { p.refresh = true })
			}),
			layout.Rigid(func(g G) D {
				return p.iconButton(g, "sort-tree", "Sort options", sortVisual, func() { p.sortOptions = !p.sortOptions })
			}),
		)
	})
	if p.sortOptions {
		for i, label := range []string{"Name A–Z", "Name Z–A", "Status", "Date modified (newest first)"} {
			if i == p.sortMode {
				label += " ✓"
			}
			p.addButton(fmt.Sprintf("sort/%d", i), label, func() { p.sortMode = i; p.sortFiles(); p.sortOptions = false })
		}
	}
	if p.browseDir != "" {
		p.navButton("parent", "Parent folder", func() { p.showFolder(filepath.Dir(p.browseDir)) })
	}
}

func (p *panel) scrollName(g G, id, label string) D {
	state := p.names[id]
	if state == nil {
		state = &layout.List{Axis: layout.Horizontal}
		p.names[id] = state
	}
	return state.Layout(g, 1, func(g G, _ int) D {
		l := material.Body1(p.th, label)
		l.MaxLines = 1
		return l.Layout(g)
	})
}

var fileBadges = map[string]struct {
	code  string
	color uint32
}{
	replica.Checking: {"…", 0x545e62}, replica.Present: {"P", 0x206b53}, replica.Removed: {"R", 0x9b3445},
	replica.Unstaged: {"U", 0x296693}, replica.Staged: {"S", 0x6a4997},
	replica.Waiting: {"W", 0x7d621c}, replica.PendingGC: {"G", 0x566776},
	"Changed": {"C", 0x915318}, "Changed staged": {"CS", 0x724277},
	"Removal selected": {"RS", 0x89305f}, "Discard selected": {"DS", 0x754b3a},
	"Restore selected": {"R+", 0x00727d}, "Unstage selected": {"U−", 0x464d91},
}

func (p *panel) fileBadge(g G, f replica.WorkFile) D {
	if f.Directory {
		return iconAt(g, browseVisual.icon, 32)
	}
	badge, ok := fileBadges[f.State]
	if !ok {
		badge.code, badge.color = "?", 0x545e62
	}
	size := max(g.Dp(33), g.Sp(30))
	g.Constraints = layout.Exact(image.Pt(size, size))
	paint.FillShape(g.Ops, rgb(badge.color), clip.Rect{Max: g.Constraints.Max}.Op())
	semantic.DescriptionOp(f.State).Add(g.Ops)
	return layout.Center.Layout(g, material.Body2(p.th, badge.code).Layout)
}

func (p *panel) fileHeader(g G, r *replica.Repo, f replica.WorkFile) D {
	b := p.click("file/" + f.Path)
	if b.Clicked(g) && f.State != replica.Checking {
		switch {
		case f.Directory:
			history := b.History()
			if len(history) > 0 && history[len(history)-1].End.Sub(history[len(history)-1].Start) >= 500*time.Millisecond {
				p.folderMenu(r, f.Path)
			} else {
				p.showFolder(f.Path)
			}
		default:
			p.closeFolderMenu()
			p.file = f.Path
		}
		g.Execute(op.InvalidateCmd{})
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(g,
		layout.Flexed(1, func(g G) D {
			return material.Clickable(g, b, func(g G) D {
				g.Constraints.Min.Y = g.Dp(48)
				return layout.Flex{Alignment: layout.Middle}.Layout(g,
					layout.Rigid(func(g G) D {
						g.Constraints.Min.Y = 0
						return layout.UniformInset(5).Layout(g, func(g G) D { return p.fileBadge(g, f) })
					}),
					layout.Flexed(1, func(g G) D {
						g.Constraints.Min.Y = 0
						return p.scrollName(g, "name/"+f.Path, filepath.Base(f.Path))
					}),
				)
			})
		}),
		layout.Rigid(func(g G) D {
			if !f.Directory {
				return D{}
			}
			if p.busy {
				g = g.Disabled()
			}
			return p.iconButton(g, "batch/"+f.Path, "Folder actions", moreVisual, func() { p.folderMenu(r, f.Path) })
		}),
	)
}

func (p *panel) fileTile(g G, r *replica.Repo, f replica.WorkFile) D {
	if !f.Directory && p.file == f.Path {
		return p.entryActions(g, f.Path, f.ReviewActions(), func(action string) {
			p.action(func() error { return r.SelectFiles([]string{f.Path}, action) })
		})
	}
	return layout.Background{}.Layout(g, func(g G) D {
		paint.FillShape(g.Ops, rgb(0x26343b), clip.Rect{Max: g.Constraints.Min}.Op())
		return D{Size: g.Constraints.Min}
	}, func(g G) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(g, layout.Rigid(func(g G) D { return p.fileHeader(g, r, f) }), layout.Rigid(func(g G) D {
			if !f.Directory || p.file != f.Path {
				return D{}
			}
			return layout.UniformInset(8).Layout(g, func(g G) D { return p.folderActions(g, r, f) })
		}))
	})
}

func (p *panel) closeFolderMenu() {
	if p.cancelFolder != nil {
		p.cancelFolder()
		p.cancelFolder = nil
	}
	p.folderPaths = nil
}

func (p *panel) folderMenu(r *replica.Repo, dir string) {
	if p.busy {
		return
	}
	p.closeFolderMenu()
	if p.file == dir {
		p.file = ""
		return
	}
	p.file = dir
	ctx, cancel := context.WithCancel(context.Background())
	p.cancelFolder = cancel
	go func() {
		contents, err := r.FolderContentsContext(ctx, dir)
		paths := make(map[string][]string)
		if err == nil {
			for _, item := range contents.Files {
				if ctx.Err() != nil {
					return
				}
				for _, action := range item.ReviewActions() {
					paths[action] = append(paths[action], item.Path)
				}
			}
		}
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case p.completed <- func() {
			if ctx.Err() != nil {
				return
			}
			cancel()
			p.cancelFolder = nil
			if p.file != dir || p.current != r || p.page != "Browse" {
				return
			}
			if err != nil {
				p.file = ""
				p.log("error", "Folder actions · "+err.Error())
				return
			}
			p.folderPaths = paths
		}:
			p.win.Invalidate()
		}
	}()
}

func (p *panel) folderActions(g G, r *replica.Repo, f replica.WorkFile) D {
	if p.folderPaths == nil {
		return material.Body2(p.th, "Reading folder…").Layout(g)
	}
	var children []layout.FlexChild
	for _, action := range []string{"Stage", "Remove", "Discard", "Restore", "Unstage"} {
		paths := p.folderPaths[action]
		if len(paths) == 0 {
			continue
		}
		label := fmt.Sprintf("%s · %d files", action, len(paths))
		children = append(children, layout.Rigid(func(g G) D {
			return layout.Inset{Top: 4}.Layout(g, func(g G) D {
				return p.button(g, "action/"+f.Path+"/"+action, label, func() {
					p.closeFolderMenu()
					p.file = ""
					p.action(func() error { return r.SelectFiles(paths, action) })
				})
			})
		}))
	}
	if len(children) == 0 {
		return material.Body2(p.th, "No available actions").Layout(g)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(g, children...)
}
