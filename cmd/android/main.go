//go:build android

package main

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"gioui.org/app"
	"gioui.org/gesture"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gioui.org/x/component"
	"gioui.org/x/explorer"

	"github.com/UberDever/muh-disk/internal/replica"
)

var versionName = "development"

var diskPalette = material.Palette{
	Bg: rgb(0x10191d), Fg: rgb(0xf4f7f8),
	ContrastBg: rgb(0x63bfe8), ContrastFg: rgb(0x10191d),
}

type panel struct {
	guides       guideReader
	license      notice
	licenseLines []string
	host         *replica.Device
	incoming     *incomingShare
	offers       []replica.Offer

	logScope                         string
	loadedLogs                       map[string]bool
	cancelSubmit                     func()
	applyingSubmit                   atomic.Bool
	cancelStage                      func()
	columns, gridLimit               int
	creating, landscape, sortOptions bool
	mimeRules                        widget.Editor
	modal                            *component.ModalLayer
	drawer                           *component.ModalSheet
	drawerList                       widget.List
	drawerEdge                       gesture.Drag
	edgeStart                        float32
	names                            map[string]*layout.List

	access                               map[string]any
	readingAccess                        bool
	picker                               *explorer.Explorer
	exporting                            bool
	peer                                 replica.Peer
	transferView                         []replica.Transfer
	transferSort                         int
	transferRowsCache                    []layout.Widget
	transferDir                          string
	mergeEditors                         map[string]*widget.Editor
	mergePeer                            map[string]string
	detached                             replica.InactiveRegistrations
	seenRevision                         uint64
	win                                  *app.Window
	th                                   *material.Theme
	volume, attachRoot, browseDir, file  string
	browseRows                           []replica.WorkFile
	folderPaths                          map[string][]string
	cancelFolder                         func()
	cancelBrowse                         func()
	browseSeq                            uint64
	browseLoading, browseFailed          bool
	sessionPeers                         map[string]*widget.Bool
	journal                              *replica.Journal
	root, page                           string
	repos                                map[string]*replica.Repo
	current                              *replica.Repo
	btn                                  map[string]*widget.Clickable
	selects                              map[string]*widget.Bool
	list, logs                           widget.List
	form                                 formViewport
	full, busy, loading                  bool
	completed                            chan func()
	rows                                 []layout.Widget
	folder, device, invitation, peerName widget.Editor
	archiveFolder, archiveDays           widget.Editor
	syncStart, syncHours, syncMinutes    widget.Editor

	sortMode int
	confirm  string
	refresh  bool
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
		page: "Repositories", loading: true, columns: 2, modal: component.NewModal(),
		btn: make(map[string]*widget.Clickable), selects: make(map[string]*widget.Bool),
		completed: make(chan func(), 4), journal: &deviceRepos.deviceLog, picker: explorer.NewExplorer(w),
	}
	// Batch log redraws without calling into Android while a replica holds a lock.
	wake, stop := make(chan struct{}, 1), make(chan struct{})
	defer close(stop)
	defer p.stopBrowse()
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
	p.drawer = component.NewModalSheet(p.modal)
	p.drawer.MaxWidth = 320
	p.drawer.LayoutModal(func(g G, _ *material.Theme, _ *component.VisibilityAnimation) D { return p.sidePanel(g) })
	p.drawerList.Axis = layout.Vertical
	p.th.Face = uiTypeface
	p.th.Shaper = firstFrameShaper()
	p.th.Palette = diskPalette
	p.th.TextSize = 17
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
			p.landscape = ev.Size.X > ev.Size.Y
			p.draw(g)
			ev.Frame(g.Ops)
			if firstFrame {
				firstFrame = false
				go p.loadRepositories()
				go p.loadAppearance()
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
	deviceRepos.mu.Lock()
	host := deviceRepos.device
	deviceRepos.mu.Unlock()
	p.completed <- func() {
		p.host = host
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
		if err := journal.RestoreHistory(""); err != nil {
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
	p.names = map[string]*layout.List{}
	p.sortOptions = false
	p.mergeEditors = map[string]*widget.Editor{}
	p.mergePeer = map[string]string{}
	prior := p.page
	p.page = page
	p.guides = guideReader{}
	p.licenseLines = nil
	if root := p.scope(); root != p.logScope {
		p.logScope = root
		p.logs.Position = layout.Position{}
		// Restore only the selected repository, off the UI thread.
		if root != "" && !p.loadedLogs[root] {
			if p.loadedLogs == nil {
				p.loadedLogs = make(map[string]bool)
			}
			p.loadedLogs[root] = true
			go func() {
				if err := p.journal.RestoreHistory(root); err != nil {
					p.journal.Add(root, "error", "Read repository log history: "+err.Error())
				}
				p.win.Invalidate()
			}()
		}
	}
	p.stopBrowse()
	p.browseLoading, p.browseFailed = false, false
	p.transferView = nil
	p.transferRowsCache = nil
	p.transferDir = ""
	p.closeFolderMenu()
	p.file = ""
	p.confirm = ""
	p.rows = nil
	p.list.Position = layout.Position{}
	p.selects = map[string]*widget.Bool{}
	if page == "Commit" && prior != "Browse" && p.current != nil {
		p.sessionPeers = map[string]*widget.Bool{}
		for _, id := range p.current.Config().Session {
			p.sessionPeers["peer/"+id] = &widget.Bool{Value: true}
		}
	}
	p.btn = map[string]*widget.Clickable{}
	p.refresh = true
	p.sortMode = 0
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
	if p.page == guidesTitle {
		if !p.guides.back() {
			p.goTo("Repositories")
		}
		return
	}
	if p.file != "" {
		p.closeFolderMenu()
		p.file = ""
		p.win.Invalidate()
		return
	}
	if p.page == "Transfers" && p.transferDir != "" {
		p.showTransfers(filepath.Dir(p.transferDir))
		return
	}
	if p.page == "Browse" {
		if p.browseDir != "" {
			p.showFolder(filepath.Dir(p.browseDir))
			return
		}
		p.goTo("Commit")
		return
	}
	if p.page == "Choose folder" && p.incoming != nil {
		p.incoming = nil
		p.goTo("Device details")
		return
	}
	if p.page == "Device details" {
		p.goTo("Devices")
		return
	}
	if p.page == "License" {
		p.goTo("Open-source licenses")
		return
	}
	if p.page == "Open-source licenses" {
		p.goTo("About")
		return
	}
	if p.page == "About" || p.page == "Choose folder" || p.page == "Grant permissions" || p.page == "Devices" {
		p.goTo("Repositories")
		return
	}
	if p.page == "Archive (TTL)" || p.page == "Sync schedule" || p.page == "Garbage collection" {
		p.goTo("Repository settings")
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
	style := material.ButtonLayout(p.th, b)
	style.Background, style.CornerRadius = rgb(0x34434a), 0
	return style.Layout(g, func(g G) D {
		return layout.Inset{Left: 12, Right: 12}.Layout(g, func(g G) D {
			label := material.Body2(p.th, text)
			label.Color = p.th.Fg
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
	p.form.fields = append(p.form.fields, formField{len(p.rows), ed})
	p.rows = append(p.rows, func(g G) D {
		return widget.Border{Color: color.NRGBA{R: 100, G: 127, B: 124, A: 255}, Width: 1, CornerRadius: 4}.Layout(g, func(g G) D { return layout.UniformInset(8).Layout(g, material.Editor(p.th, ed, hint).Layout) })
	})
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
func (p *panel) draw(g G) D {
	if p.page != "Repositories" || p.full || p.modal.Visible() {
		if _, ok := g.Event(key.Filter{Name: key.NameBack}); ok {
			if p.modal.Visible() && !p.landscape {
				p.drawer.Disappear(g.Now)
			} else {
				p.back()
			}
			g.Execute(op.InvalidateCmd{})
		}
	}
	content := func(g G) D { return layout.UniformInset(12).Layout(g, p.screen) }
	if p.landscape {
		p.modal.State = component.Invisible
		return layout.Flex{}.Layout(g, layout.Rigid(func(g G) D {
			w := min(g.Dp(280), g.Constraints.Max.X/3)
			g.Constraints.Min.X, g.Constraints.Max.X = w, w
			return p.sidePanel(g)
		}), layout.Flexed(1, content))
	}
	dims := content(g)
	if !p.modal.Visible() && !p.full {
		for {
			e, ok := p.drawerEdge.Update(g.Metric, g.Source, gesture.Horizontal)
			if !ok {
				break
			}
			switch e.Kind {
			case pointer.Press:
				p.edgeStart = e.Position.X
			case pointer.Drag:
				if e.Position.X-p.edgeStart >= float32(g.Dp(32)) {
					p.drawer.Appear(g.Now)
				}
			}
		}
		pass := pointer.PassOp{}.Push(g.Ops)
		edge := clip.Rect{Max: image.Pt(g.Dp(20), g.Constraints.Max.Y)}.Push(g.Ops)
		p.drawerEdge.Add(g.Ops)
		edge.Pop()
		pass.Pop()
	}
	p.modal.Layout(g, p.th)
	return dims
}

func (p *panel) screen(g G) D {
	if p.full {
		return p.logPane(g)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(g, layout.Rigid(func(g G) D {
		return p.header(g)
	}), layout.Flexed(1, func(g G) D {
		if p.page == "License" {
			return p.licenseReader(g)
		}
		if p.page == guidesTitle {
			return p.guides.layout(g, p.th, launchIntent)
		}
		p.rows = nil
		p.pageRows(g)
		p.form.prepare(g, &p.list)
		rows := append([]layout.Widget(nil), p.rows...)
		return material.List(p.th, &p.list).Layout(g, len(rows), func(g G, i int) D { return layout.Inset{Top: 5, Bottom: 3}.Layout(g, rows[i]) })
	}), layout.Rigid(func(g G) D {
		if p.page == "License" || p.page == guidesTitle {
			return D{}
		}
		h := min(g.Dp(180), g.Constraints.Max.Y/3)
		g.Constraints.Min.Y = h
		g.Constraints.Max.Y = h
		return p.logPane(g)
	}))
}
func (p *panel) logPane(g G) D {
	title, toggle := "Events", "Full log"
	var events []replica.Event
	if p.full {
		title, toggle = "Full log", "Collapse"
		events = p.journal.Events(p.scope(), 2000)
	} else {
		events = p.journal.RecentEvents(p.scope())
	}
	if p.current == nil {
		if p.full {
			title = "App log"
		} else {
			title = "App events"
		}
	} else if p.full {
		title = p.current.Config().Name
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
			message := e.Message
			if !p.full && e.Summary != "" {
				message = e.Summary
			}
			s := material.Label(p.th, p.th.TextSize*13/16, e.At.UTC().Format(clock)+" UTC · "+message)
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
	current := p.current
	name := archiveName(current, time.Now())
	go func() {
		dst, err := p.picker.CreateFile(name)
		if err == nil {
			err = errors.Join(exportJournal(dst, p.journal, current, versionName, readPlatform()), dst.Close())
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
	p.gridLimit = max(1, (g.Constraints.Max.X+g.Dp(6))/max(1, g.Dp(54)))
	r := p.current
	switch p.page {
	case "About":
		p.aboutRows()
	case "Open-source licenses":
		p.licenseRows()
	case "Devices":
		p.deviceRows()
	case "Device details":
		p.deviceDetails()
	case "Grant permissions":
		p.permissionRows()
	case "Repositories":
		p.repositoryList()

	case "Choose folder":
		p.label("Repository folder")
		p.input(&p.folder, filepath.Join(p.volume, "photos"))
		if p.incoming != nil {
			p.label("From " + p.incoming.from.Label() + " · " + p.incoming.offer.Name)
			p.label("Use a folder without a registry. This device will use the shared MIME rules.")
			p.tiles(workTile("accept", "Accept and sync", attachVisual, p.attachFolder))
		} else if p.creating {
			p.label("Blob MIME types")
			p.input(&p.mimeRules, "Comma-separated MIME types")
			p.label("Matching files use blob storage. Devices that accept this repository receive the same rules.")
			p.creationPeers()
			p.tiles(workTile("create-folder", "Create repository", createVisual, p.attachFolder))
		} else {
			p.tiles(workTile("attach-folder", "Attach repository", attachVisual, p.attachFolder))
		}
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
		if cfg, ok := p.detached[root]; ok && !p.creating {
			p.forgetRows(root, cfg)
		}

	case "Repository":
		p.tiles(
			navTile("peers", "Peers", peersVisual, func() { p.goTo("Peers") }),
			navTile("commit", "Commit", commitVisual, func() { p.goTo("Commit") }),
			navTile("transfers", "Transfers", transfersVisual, func() { p.goTo("Transfers") }),
			navTile("settings", "Settings", settingsVisual, func() {
				p.goTo("Repository settings")
			}),
		)

	case "Peers":
		p.peerRows(r)
	case "Peer details":
		p.peerDetails(r)
	case "Repository settings":
		c := r.Config()
		p.label(c.Name)
		p.label(r.Folder)
		h, o := r.Heads()
		p.label("HEAD  " + h)
		p.label("OLD_HEAD  " + o)
		p.label("Repository ID · " + c.RepositoryID)
		p.label("Device · " + c.Device)
		rules := r.BlobRules()
		if rules == "" {
			rules = "None (all files inline)"
		}
		p.label("Blob MIME types")
		p.label(rules)
		p.appearanceRows()
		p.tiles(
			navTile("sync-schedule", "Sync schedule", scheduleVisual, func() { p.openSyncSchedule(r) }),
			navTile("archive", "Archive (TTL)", archiveVisual, func() { p.openArchive(r) }),
			navTile("gc", "Garbage collection", gcVisual, func() { p.goTo("Garbage collection") }),
		)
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
	case "Commit":
		p.commitRows(r)
	case "Browse":
		p.browser(r)
	case "Transfers":
		p.transferRows(g, r)
	case "Garbage collection":
		p.label("Remove unused blobs and abandoned transfer files on this device. A folder is removed when its last file is deleted.")
		p.tiles(workTile("run-gc", "Run GC", gcVisual, func() { p.action(r.CollectGarbage) }))
	case "Archive (TTL)":
		p.archiveRows(r)
	case "Sync schedule":
		p.syncScheduleRows(r)
	}
}
