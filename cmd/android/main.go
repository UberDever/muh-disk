//go:build android

package main

import (
	"errors"
	"fmt"
	"gioui.org/app"
	"gioui.org/font/gofont"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gioui.org/x/explorer"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
	"image/color"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type G = layout.Context
type D = layout.Dimensions

var versionName = "development"

// Use the native 0.2 colors on every screen, including the first frame.
var diskPalette = material.Palette{
	Bg:         color.NRGBA{R: 16, G: 25, B: 29, A: 255},
	Fg:         color.NRGBA{R: 235, G: 244, B: 242, A: 255},
	ContrastBg: color.NRGBA{R: 132, G: 223, B: 204, A: 255},
	ContrastFg: color.NRGBA{R: 11, G: 45, B: 41, A: 255},
}

type panel struct {
	access                               map[string]any
	picker                               *explorer.Explorer
	exporting                            bool
	peer                                 replica.Peer
	transferView                         []replica.Transfer
	mergeEditors                         map[string]*widget.Editor
	mergePeer                            map[string]string
	detached                             replica.InactiveRegistrations
	seenRevision                         uint64
	win                                  *app.Window
	th                                   *material.Theme
	volume, attachRoot, browseDir, file  string
	browseRows                           []replica.WorkFile
	folderContents                       *replica.FolderContents
	browseSeq                            uint64
	sessionPeers                         map[string]*widget.Bool
	journal                              *replica.Journal
	root, page                           string
	repos                                map[string]*replica.Repo
	current                              *replica.Repo
	btn                                  map[string]*widget.Clickable
	selects                              map[string]*widget.Bool
	list, logs                           widget.List
	full, busy, loading                  bool
	completed                            chan func()
	rows                                 []layout.Widget
	folder, device, invitation, peerName widget.Editor
	archiveFolder, archiveDays           widget.Editor
	syncStart, syncHours, syncMinutes    widget.Editor

	sortMode, groupMode int
	confirm             string
	refresh             bool
}

func main() {
	go func() {
		for {
			w := new(app.Window)
			w.Option(app.Title("muh disk"), app.StatusColor(diskPalette.Bg), app.NavigationColor(diskPalette.Bg))
			if err := run(w); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
		}
	}()
	app.Main()
}
func run(w *app.Window) error {
	p := &panel{
		win: w, th: material.NewTheme(),
		page: "Repositories", loading: true,
		btn: make(map[string]*widget.Clickable), selects: make(map[string]*widget.Bool),
		completed: make(chan func(), 4), journal: &deviceRepos.deviceLog, picker: explorer.NewExplorer(w),
	}
	// Batch log redraws without calling into Android while a replica holds a lock.
	wake, stop := make(chan struct{}, 1), make(chan struct{})
	defer close(stop)
	p.journal.SetNotify(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	defer p.journal.SetNotify(nil)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-wake:
				w.Invalidate()
				time.Sleep(100 * time.Millisecond)
			}
		}
	}()
	p.th.Shaper = text.NewShaper(text.NoSystemFonts(), text.WithCollection(gofont.Regular()))
	p.th.Palette = diskPalette
	p.th.TextSize *= 1.2
	for _, ed := range []*widget.Editor{&p.folder, &p.device, &p.invitation, &p.peerName, &p.archiveFolder, &p.archiveDays, &p.syncStart, &p.syncHours, &p.syncMinutes} {
		ed.SingleLine = true
	}
	p.syncHours.InputHint = key.HintNumeric
	p.syncMinutes.InputHint = key.HintNumeric
	p.list.Axis = layout.Vertical
	p.logs.Axis = layout.Vertical
	p.logs.ScrollToEnd = true
	firstFrame := true
	var ops op.Ops
	for {
		ev := w.Event()
		p.picker.ListenEvents(ev)

		switch ev := ev.(type) {
		case app.DestroyEvent:
			return errors.Join(ev.Err, deviceRepos.close(p.journal))
		case app.FrameEvent:
		drain:
			for {
				select {
				case f := <-p.completed:
					f()
				default:
					break drain
				}
			}
			g := app.NewContext(&ops, ev)
			paint.Fill(g.Ops, p.th.Bg)
			layout.UniformInset(12).Layout(g, p.draw)
			ev.Frame(g.Ops)
			if firstFrame {
				firstFrame = false
				go p.loadRepositories()
				go func() {
					shaper := text.NewShaper(text.WithCollection(gofont.Regular()))
					p.completed <- func() { p.th.Shaper = shaper }
					w.Invalidate()
				}()
			}
		}
	}
}

// loadRepositories runs after the first frame. Only the event loop installs
// the result, so it can still draw the log while existing replicas open.
func (p *panel) loadRepositories() {
	volume, err := sharedVolume()
	var dir string
	var repos map[string]*replica.Repo
	var detached replica.InactiveRegistrations
	if err == nil {
		dir, repos, detached, err = readRepositories(p.journal)
	}
	p.completed <- func() {
		p.loading = false
		if err != nil {
			p.log("error", "Could not open repositories: "+err.Error())
			return
		}
		p.root, p.volume, p.repos, p.detached = dir, volume, repos, detached
	}
	p.win.Invalidate()
}

func readRepositories(journal *replica.Journal) (string, map[string]*replica.Repo, replica.InactiveRegistrations, error) {
	deviceRepos.mu.Lock()
	defer deviceRepos.mu.Unlock()
	dir, err := app.DataDir()
	if err != nil {
		return "", nil, nil, err
	}
	deviceRepos.journal = journal
	if err := journal.StartDisk(filepath.Join(dir, "logs")); err != nil {
		journal.Add("", "error", "Could not open device logs: "+err.Error())
	} else {
		if err := journal.RestoreHistory(); err != nil {
			journal.Add("", "error", "Read device log history: "+err.Error())
		}
		journal.Add("", "info", "muh disk "+versionName+" · opened device logs")
	}
	dir = filepath.Join(dir, "repositories")
	repos, detached, err := deviceRepos.openForegroundLocked(dir, journal)
	if err == nil {
		if err := scheduleArchiveFromSettings(dir); err != nil {
			journal.Add("", "error", err.Error())
		}
		if err := scheduleSyncFromSettings(dir); err != nil {
			journal.Add("", "error", err.Error())
		}
	}
	return dir, repos, detached, err
}

func (p *panel) scope() string {
	if p.current != nil {
		return p.current.Root
	}
	return ""
}
func (p *panel) log(level, msg string) { p.journal.Add(p.scope(), level, msg) }
func (p *panel) action(fn func() error) {
	if p.busy {
		return
	}
	p.busy = true
	scope := p.scope()
	go func() {
		e := fn()
		if e != nil {
			p.journal.AddError(scope, e)
		}
		p.completed <- func() { p.busy = false; p.refresh = true }
		p.win.Invalidate()
	}()
}
func (p *panel) goTo(page string) {
	p.mergeEditors = map[string]*widget.Editor{}
	p.mergePeer = map[string]string{}
	prior := p.page
	p.page = page
	p.browseSeq++
	p.transferView = nil
	p.confirm = ""
	p.rows = nil
	p.list.Position = layout.Position{}
	p.selects = map[string]*widget.Bool{}
	if page == "Commit + sync" && prior != "Browse" && p.current != nil {
		p.sessionPeers = map[string]*widget.Bool{}
		for _, id := range p.current.Config().Session {
			p.sessionPeers["peer/"+id] = &widget.Bool{Value: true}
		}
	}
	p.btn = map[string]*widget.Clickable{}
	p.refresh = true
	p.sortMode = 0
	p.groupMode = 0
	p.win.Invalidate()
}
func (p *panel) back() {
	if p.full {
		p.toggleLog()
		return
	}
	if p.page == "Repositories" {
		return
	}
	if p.page == "Browse" {
		if p.file != "" {
			p.file = ""
			p.confirm = ""
			p.refresh = true
			p.win.Invalidate()
			return
		}
		if p.browseDir != "" {
			p.showFolder(filepath.Dir(p.browseDir))
			return
		}
		p.goTo("Commit + sync")
		return
	}
	if p.page == "Choose folder" || p.page == "Grant permissions" {
		p.goTo("Repositories")
		return
	}
	if p.page == "Archive (TTL)" || p.page == "Sync schedule" {
		p.goTo("Repository info")
		return
	}
	if p.page == "Peer details" {
		p.goTo("Peers")
		return
	}
	if p.page == "Repository" {
		p.current = nil
		p.goTo("Repositories")
	} else {
		p.goTo("Repository")
	}
}
func (p *panel) click(id string) *widget.Clickable {
	if p.btn[id] == nil {
		p.btn[id] = new(widget.Clickable)
	}
	return p.btn[id]
}
func (p *panel) button(g G, id, text string, fn func()) D {
	if p.busy {
		g = g.Disabled()
	}
	return p.activeButton(g, id, text, fn)
}
func (p *panel) navButton(id, text string, fn func()) {
	p.rows = append(p.rows, func(g G) D { return p.activeButton(g, id, text, fn) })
}
func (p *panel) activeButton(g G, id, text string, fn func()) D {
	b := p.click(id)
	if b.Clicked(g) {
		fn()
		// Rows for this frame already exist. Request a frame for the new page.
		g.Execute(op.InvalidateCmd{})
	}
	// A 33 dp button at the old text size becomes 40 dp. Allow the same
	// extra space on every button when Android enlarges system fonts.
	h := min(g.Constraints.Max.Y, max(g.Dp(40), g.Sp(40)))
	g.Constraints.Min.Y, g.Constraints.Max.Y = h, h
	return material.ButtonLayout(p.th, b).Layout(g, func(g G) D {
		return layout.Inset{Left: 12, Right: 12}.Layout(g, func(g G) D {
			label := material.Body2(p.th, text)
			label.Color = p.th.Palette.ContrastFg
			label.MaxLines = 1
			return label.Layout(g)
		})
	})
}
func (p *panel) addButton(id, text string, fn func()) {
	p.rows = append(p.rows, func(g G) D { return p.button(g, id, text, fn) })
}
func (p *panel) label(text string) { p.rows = append(p.rows, material.Body1(p.th, text).Layout) }
func (p *panel) input(ed *widget.Editor, hint string) {
	p.rows = append(p.rows, func(g G) D {
		return widget.Border{Color: color.NRGBA{R: 100, G: 127, B: 124, A: 255}, Width: 1, CornerRadius: 4}.Layout(g, func(g G) D { return layout.UniformInset(8).Layout(g, material.Editor(p.th, ed, hint).Layout) })
	})
}
func (p *panel) check(id, text string) {
	item := p.selects[id]
	if item == nil {
		item = new(widget.Bool)
		p.selects[id] = item
	}
	p.rows = append(p.rows, material.CheckBox(p.th, item, text).Layout)
}
func (p *panel) selected(prefix string) []string {
	var out []string
	for k, b := range p.selects {
		if b.Value && strings.HasPrefix(k, prefix) {
			out = append(out, strings.TrimPrefix(k, prefix))
		}
	}
	sort.Strings(out)
	return out
}
func (p *panel) controls(prefix string, keys []string, sorts, groups []string) {
	p.addButton(prefix+"all", "Select all / clear", func() {
		all := len(keys) > 0
		for _, k := range keys {
			v := p.selects[prefix+k]
			all = all && v != nil && v.Value
		}
		for _, k := range keys {
			if v := p.selects[prefix+k]; v != nil {
				v.Value = !all
			}
		}
	})
	p.addButton(prefix+"sort", "Sort by "+sorts[p.sortMode], func() { p.sortMode = (p.sortMode + 1) % len(sorts) })
	p.addButton(prefix+"group", "Group by "+groups[p.groupMode], func() { p.groupMode = (p.groupMode + 1) % len(groups) })
}
func (p *panel) draw(g G) D {
	if p.page != "Repositories" || p.full {
		if _, ok := g.Event(key.Filter{Name: key.NameBack}); ok {
			p.back()
			g.Execute(op.InvalidateCmd{})
		}
	}
	if p.full {
		return p.logPane(g)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(g, layout.Rigid(func(g G) D {
		title := p.page
		if p.page == "Repository" && p.current != nil {
			title = p.current.Config().Name
		}
		return material.H5(p.th, title).Layout(g)
	}), layout.Flexed(1, func(g G) D {
		p.rows = nil
		p.pageRows(g)
		rows := append([]layout.Widget(nil), p.rows...)
		return material.List(p.th, &p.list).Layout(g, len(rows), func(g G, i int) D { return layout.Inset{Top: 5, Bottom: 3}.Layout(g, rows[i]) })
	}), layout.Rigid(func(g G) D {
		h := min(g.Dp(180), g.Constraints.Max.Y/3)
		g.Constraints.Min.Y = h
		g.Constraints.Max.Y = h
		return p.logPane(g)
	}))
}
func (p *panel) logPane(g G) D {
	title, toggle := "Recent events", "Full log"
	var events []replica.Event
	if p.full {
		title, toggle = "Full log", "Collapse"
		events = p.journal.Events(p.scope(), 2000)
	} else {
		events = p.journal.RecentEvents(p.scope())
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(g, layout.Rigid(func(g G) D {
		return p.logHeader(g, title, toggle)
	}), layout.Flexed(1, func(g G) D {
		return material.List(p.th, &p.logs).Layout(g, len(events), func(g G, i int) D {
			e := events[len(events)-i-1]
			clock := "15:04:05"
			if p.full {
				clock = "02 Jan 15:04:05.000"
			}
			repo := ""
			if p.current == nil {
				if r := p.repos[e.Repo]; r != nil {
					repo = " · " + r.Config().Name
				}
			}
			message := e.Message
			if !p.full && e.Summary != "" {
				message = e.Summary
			}
			s := material.Label(p.th, p.th.TextSize*13/16, e.At.UTC().Format(clock)+" UTC"+repo+" · "+message)
			if !p.full {
				s.MaxLines = 2
			}
			switch e.Level {
			case "error":
				s.Color = color.NRGBA{R: 255, G: 181, B: 167, A: 255}
			case "waiting", "warning":
				s.Color = color.NRGBA{R: 245, G: 202, B: 128, A: 255}
			case "done", "result":
				s.Color = p.th.Palette.ContrastBg
			default:
				s.Color = color.NRGBA{R: 156, G: 205, B: 242, A: 255}
			}
			return layout.Inset{Top: 3}.Layout(g, s.Layout)
		})
	}))
}
func (p *panel) logHeader(g G, title, toggle string) D {
	const gap unit.Dp = 6
	// Reserve the same width for both actions, including when Full log
	// changes to Collapse. Stack the heading when a narrow screen needs it.
	width := min(g.Dp(24)+g.Sp(86), max(0, (g.Constraints.Max.X-g.Dp(gap))/2))
	actions := func(g G) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(g,
			layout.Rigid(func(g G) D {
				g.Constraints.Min.X, g.Constraints.Max.X = width, width
				if p.exporting {
					g = g.Disabled()
				}
				return p.activeButton(g, "export-logs", "Export logs", p.exportLogs)
			}),
			layout.Rigid(layout.Spacer{Width: gap}.Layout),
			layout.Rigid(func(g G) D {
				g.Constraints.Min.X, g.Constraints.Max.X = width, width
				return p.activeButton(g, "togglelog", toggle, p.toggleLog)
			}))
	}
	heading := material.Body1(p.th, title).Layout
	if g.Constraints.Max.X < 2*width+2*g.Dp(gap)+g.Sp(p.th.TextSize*4) {
		return layout.Flex{Axis: layout.Vertical}.Layout(g, layout.Rigid(heading),
			layout.Rigid(func(g G) D { return layout.E.Layout(g, actions) }))
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(g, layout.Flexed(1, heading),
		layout.Rigid(layout.Spacer{Width: gap}.Layout), layout.Rigid(actions))
}
func (p *panel) toggleLog() {
	p.full = !p.full
	p.logs.Position = layout.Position{}
}
func (p *panel) exportLogs() {
	p.exporting = true
	scope := p.scope()
	catalogRoot := p.root
	name := "muh-disk-logs-" + time.Now().Format("20060102-150405") + ".zip"
	go func() {
		dst, err := p.picker.CreateFile(name)
		if err == nil {
			err = errors.Join(p.journal.ExportLogs(dst, deviceSnapshot(catalogRoot)), dst.Close())
		}
		switch {
		case err == nil:
			p.journal.Add(scope, "result", "Saved log archive · "+name)
		case !errors.Is(err, explorer.ErrUserDecline):
			p.journal.Add(scope, "error", "Export logs: "+err.Error())
		}
		p.completed <- func() { p.exporting = false }
		p.win.Invalidate()
	}()
}

func (p *panel) pageRows(g G) {
	r := p.current
	switch p.page {
	case "Grant permissions":
		p.permissionRows()
	case "Repositories":
		p.navButton("permissions", "Grant permissions", func() { p.goTo("Grant permissions"); p.readAccess() })
		if p.loading {
			p.label("Opening repositories…")
			return
		}
		if p.root == "" {
			p.addButton("retry-open", "Retry opening repositories", func() {
				p.loading = true
				go p.loadRepositories()
			})
			return
		}
		var roots []string
		names := make(map[string]int, len(p.repos))
		for k, repo := range p.repos {
			roots = append(roots, k)
			names[repo.Config().Name]++
		}
		sort.Strings(roots)
		sort.SliceStable(roots, func(i, j int) bool { return p.repos[roots[i]].Config().Name < p.repos[roots[j]].Config().Name })
		for _, k := range roots {
			repo := p.repos[k]
			label := repo.Config().Name
			if names[label] > 1 {
				label = fmt.Sprintf("%s · %.12s", repo.Folder, repo.ID)
			}
			p.navButton(k, label, func() { p.current = repo; p.goTo("Repository") })
		}
		roots = roots[:0]
		for root := range p.detached {
			roots = append(roots, root)
		}
		sort.Strings(roots)
		for _, root := range roots {
			cfg := p.detached[root]
			p.addButton("attach"+root, "Open "+cfg.Name, func() { p.chooseFolder(root, cfg.Name) })
			p.forgetRows(root, cfg)
		}
		p.addButton("create", "Create repository", func() { p.chooseFolder("", "") })
		p.addButton("open-folder", "Open existing folder", func() { p.chooseFolder("", "") })
		p.addButton("update-app", "Update app", func() {
			p.action(func() error {
				p.journal.Add("", "result", "Checking GitHub for an app update")
				message, err := checkAppUpdate()
				if err == nil {
					p.journal.Add("", "result", message)
				}
				return err
			})
		})
	case "Choose folder":
		p.label("Repository folder")
		p.input(&p.folder, filepath.Join(p.volume, "photos"))
		p.addButton("attach", "Use this folder", p.attachFolder)
		p.addButton("access", "Storage access", func() {
			if err := openStorageSettings(); err != nil {
				p.log("error", err.Error())
			}
		})
		p.label("On GrapheneOS, give Storage Scopes access to this folder.")
		root := p.attachRoot
		if root == "" {
			root, _ = p.detached.ForFolder("", p.chosenFolder())
		}
		if cfg, ok := p.detached[root]; ok {
			p.forgetRows(root, cfg)
		}

	case "Repository":
		for _, page := range []string{"Peers", "Commit + sync", "Transfers", "Repository info", "Garbage collection"} {
			p.navButton(page, page, func() {
				if page == "Repository info" {
					p.device.SetText(r.Config().Device)
				}
				p.goTo(page)
			})
		}
	case "Peers":
		p.peerRows(r)
	case "Peer details":
		p.peerDetails(r)
	case "Repository info":
		c := r.Config()
		p.label(c.Name)
		p.label(r.Folder)
		h, o := r.Heads()
		p.label("HEAD  " + h)
		p.label("OLD_HEAD  " + o)
		p.input(&p.device, "Device name")
		p.addButton("rename", "Save device name", func() {
			if e := r.Rename(p.device.Text()); e != nil {
				p.log("error", e.Error())
			} else {
				p.log("result", "Saved device name")
			}
		})
		p.navButton("sync-schedule", "Sync schedule", func() { p.openSyncSchedule(r) })
		p.navButton("archive", "Archive (TTL)", func() { p.openArchive(r) })
		p.addButton("detach", "Detach repository", func() { p.confirm = "detach" })
		if p.confirm == "detach" {
			p.label("Detach this replica? Its files stay on this device.")
			p.addButton("yes", "Confirm detach", func() {
				p.action(func() error {
					if err := deviceRepos.detach(r); err != nil {
						return err
					}
					p.completed <- func() {
						p.detached[r.Root] = r.Config()
						delete(p.repos, r.Root)
						if p.current == r {
							p.current = nil
							p.goTo("Repositories")
						}
					}
					return errors.Join(updateSyncJob(), updateArchiveJob())
				})
			})
		}
	case "Commit + sync":
		p.commitRows(r)
	case "Browse":
		p.browser(r)
	case "Transfers":
		p.transferRows(g, r)
	case "Garbage collection":
		p.label("Remove unused blobs and abandoned transfer files on this device. A folder is removed when its last file is deleted.")
		p.addButton("run-gc", "Run GC", func() { p.action(r.CollectGarbage) })
	case "Archive (TTL)":
		p.archiveRows(r)
	case "Sync schedule":
		p.syncScheduleRows(r)
	}
}
