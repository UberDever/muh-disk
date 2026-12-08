package main

import (
	"context"
	"fmt"
	"image/color"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/io/clipboard"

	"gioui.org/layout"
	"gioui.org/op"

	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/engine"
)

func main() {
	go func() {
		w := new(app.Window)
		w.Option(app.Title("muh-disk"), app.StatusColor(backgroundColor), app.NavigationColor(backgroundColor))
		p := &panel{runtime: &deviceRepos, viewDone: make(chan struct{}), viewGeneration: 1, window: w, theme: material.NewTheme(), results: make(chan outcome, 16), page: "home", buttons: make(map[string]*widget.Clickable)}
		p.theme.Shaper = text.NewShaper(text.WithCollection(gofont.Collection()))
		p.theme.Palette = material.Palette{Fg: textColor, Bg: backgroundColor, ContrastBg: accentColor, ContrastFg: onAccent}
		p.scroll.Axis = layout.Vertical
		for _, e := range []*widget.Editor{&p.scheduleTime, &p.folder, &p.device, &p.port, &p.peer, &p.receivePattern, &p.mime, &p.threshold, &p.originalTTL} {
			e.SingleLine = true
		}
		p.device.SetText("phone")
		p.setRetentionMode(0)
		p.display()
	}()
	app.Main()
}

var (
	backgroundColor = color.NRGBA{R: 16, G: 25, B: 29, A: 255}
	textColor       = color.NRGBA{R: 235, G: 244, B: 242, A: 255}
	secondaryText   = color.NRGBA{R: 180, G: 199, B: 196, A: 255}
	accentColor     = color.NRGBA{R: 132, G: 223, B: 204, A: 255}
	onAccent        = color.NRGBA{R: 11, G: 45, B: 41, A: 255}
	buttonColor     = color.NRGBA{R: 38, G: 56, B: 56, A: 255}
	outlineColor    = color.NRGBA{R: 100, G: 127, B: 124, A: 255}
	errorColor      = color.NRGBA{R: 255, G: 181, B: 167, A: 255}
)

type decision struct {
	path, flag string
	selected   widget.Bool
}
type panel struct {
	drawerOpen                                               bool
	drawerScroll                                             widget.List
	menuButton, dismissDrawer                                widget.Clickable
	detailParents                                            map[string]string
	logScroll                                                widget.List
	fullLog                                                  bool
	jobFilter                                                string
	jobFilterOpen                                            bool
	logToggle                                                widget.Clickable
	logScope                                                 string
	logZone                                                  *time.Location
	notificationsChecked, notificationsBlocked               bool
	viewGeneration, busyView                                 uint64
	viewSession                                              *session
	runtime                                                  *repoRuntime
	scheduleTime                                             widget.Editor
	daemonNext                                               time.Time
	daemonStatus, daemonDetail                               string
	viewDone                                                 chan struct{}
	startOnFrame                                             bool
	defaultFolder                                            string
	showPattern, showStorage                                 bool
	blobTag                                                  string
	listedBlobs                                              []catalog.Blob
	blobsLoaded                                              bool
	receivePattern                                           widget.Editor
	retention                                                widget.Enum
	editingMIME                                              string
	mimeList                                                 []string
	refreshing                                               *session
	refreshError                                             string
	reviewLines                                              []string
	removals                                                 map[string]catalog.LocalRemoval
	removeArmed                                              string
	preparedRemoval                                          *catalog.LocalRemoval
	foundPeer, probeText, historyPeer, resetPeer             string
	localAddresses                                           []string
	localRefresh                                             time.Time
	locations                                                places
	choices                                                  []*decision
	reviewed                                                 bool
	window                                                   *app.Window
	theme                                                    *material.Theme
	buttons                                                  map[string]*widget.Clickable
	folder, device, port, peer, mime, threshold, originalTTL widget.Editor
	scroll                                                   widget.List
	results                                                  chan outcome
	current                                                  *session
	state                                                    engine.Status
	page, busy                                               string
	loaded, deleteArmed, hold                                bool
	view                                                     uintptr
	interrupt                                                context.CancelFunc
	nextPoll, nextJobPoll                                    time.Time
	rows                                                     []layout.Widget
}

func (p *panel) display() {
	var ops op.Ops
	for {
		switch ev := p.window.Event().(type) {
		case app.AndroidViewEvent:
			p.view = ev.View
			if ev.View == 0 {
				deviceWindow.CompareAndSwap(p.window, nil)
			} else {
				deviceWindow.Store(p.window)
				p.startOnFrame = true
				p.daemonNext = time.Time{}
			}
		case app.DestroyEvent:
			p.shutdown()
			return
		case app.FrameEvent:
			g := app.NewContext(&ops, ev)
			if !p.loaded {
				p.loaded = true
				volume, err := sharedVolume()
				if err != nil {
					p.feedback(err.Error(), true)
				} else {
					p.defaultFolder = filepath.Join(volume, "Documents", "muh-disk")
				}
				v, err := readPlaces()
				if err != nil {
					p.feedback("Could not read repository list: "+err.Error(), true)
				}
				p.locations = v
			}
			if p.startOnFrame {
				p.startOnFrame = false
				p.logZone = androidLocalNow().Location()
				if len(p.locations.Folders) > 0 {
					if err := daemonOpen(); err != nil {
						p.feedback(err.Error(), true)
					}
				}
			}
			for draining := true; draining; {
				select {
				case r := <-p.results:
					p.accept(r)
				default:
					draining = false
				}
			}
			if p.view != 0 && !p.notificationsChecked && len(p.locations.Folders) > 0 {
				p.notificationsChecked = true
				if err := offerDaemonNotifications(p.view); err != nil {
					p.feedback(err.Error(), true)
				}
			}
			p.render(g)
			ev.Frame(g.Ops)
		}
	}
}

func (p *panel) goTo(page string) {
	from := p.page
	if from != page || p.viewSession != p.current {
		p.viewGeneration++
		p.viewSession = p.current
	}
	p.fullLog = false
	if page == "review" || from == "review" {
		p.clearDecisions()
	}
	if page == "jobs" {
		p.nextJobPoll = time.Time{}
		p.jobFilter = ""
		p.jobFilterOpen = false
	}
	p.page = page
	p.drawerOpen = false
	if page == "schedule" {
		p.scheduleTime.SetText(p.state.Schedule.At)
	}
	if page == "mime" {
		p.editingMIME = ""
		p.mime.SetText("")
		p.mimeList, _ = catalog.MIMERules(p.state.Rules.MIME)
	}
	p.showPattern, p.showStorage = false, false
	if page == "blobs" || from == "blobs" {
		p.selectBlobTag("pending")
	}
	p.receivePattern.SetText("")
	p.resetPeer, p.historyPeer = "", ""
	if page == "settings" && from != "mime" {
		p.threshold.SetText(strconv.FormatInt(p.state.Rules.MinBytes, 10))
		p.setRetentionMode(p.state.Rules.OriginalTTL)
		p.device.SetText(p.state.Name)
		p.port.SetText(strconv.Itoa(p.state.Port))
	}
	p.scroll.Position = layout.Position{}
	p.deleteArmed = false
	p.window.Invalidate()
}

// Capture the initiating view on the UI goroutine, before starting an operation.
func (p *panel) foregroundResult(root string) func(outcome) {
	if p.viewGeneration == 0 {
		p.viewGeneration = 1
	}
	generation := p.viewGeneration
	p.busyView = generation
	events := &p.repos().events
	events.add(root, logDetail, p.busy)
	return func(r outcome) {
		r.view = generation
		r.logResult(events, root)
		p.deliver(r)
	}
}

func (p *panel) label(s string, size unit.Sp, c color.NRGBA, weight font.Weight) {
	l := material.Label(p.theme, size, s)
	l.Color, l.Font.Weight = c, weight
	p.rows = append(p.rows, l.Layout)
}
func (p *panel) title(s string)   { p.label(s, 30, textColor, font.Bold) }
func (p *panel) heading(s string) { p.label(s, 20, textColor, font.SemiBold) }
func (p *panel) note(s string)    { p.label(s, 15, secondaryText, font.Normal) }

func (p *panel) button(g layout.Context, id, label string, primary, enabled bool, clicked func()) {
	row := p.buttonWidget(g, id, label, primary, enabled, clicked)
	p.rows = append(p.rows, row)
}

func (p *panel) buttonWidget(g layout.Context, id, label string, primary, enabled bool, clicked func()) layout.Widget {
	b := p.buttons[id]
	if b == nil {
		b = new(widget.Clickable)
		p.buttons[id] = b
	}
	if b.Clicked(g) && enabled {
		clicked()
		p.window.Invalidate()
	}
	style := material.Button(p.theme, b, label)
	style.CornerRadius, style.TextSize = 9, 15
	style.Inset = layout.Inset{Top: 11, Bottom: 11, Left: 14, Right: 14}
	if !primary {
		style.Background, style.Color = buttonColor, textColor
	}
	return func(g layout.Context) layout.Dimensions {
		if !enabled {
			g = g.Disabled()
		}
		return style.Layout(g)
	}
}
func (p *panel) field(label, hint string, editor *widget.Editor) {
	p.label(label, 14, textColor, font.Medium)
	p.rows = append(p.rows, func(g layout.Context) layout.Dimensions {
		g.Constraints.Min.X = g.Constraints.Max.X
		return widget.Border{Color: outlineColor, Width: 1, CornerRadius: 8}.Layout(g, func(g layout.Context) layout.Dimensions {
			return layout.UniformInset(11).Layout(g, material.Editor(p.theme, editor, hint).Layout)
		})
	})
}
func (p *panel) act(g layout.Context, id, label string, primary, background bool, args ...string) {
	p.button(g, id, label, primary, p.busy == "", func() { p.hold = false; p.run(label, background, args...) })
}
func (p *panel) disclosure(g layout.Context, id, show, hide string, open *bool) {
	label := show
	if *open {
		label = hide
	}
	p.button(g, id, label, false, true, func() { *open = !*open })
}
func (p *panel) nav(g layout.Context, page, title string) {
	p.button(g, "nav-"+page, title, false, true, func() { p.enterPage(page, p.page) })
}

func (p *panel) repoPage(g layout.Context) {
	p.title(pageTitle(p.page))
	p.note(p.state.Root)
	if p.busy != "" && p.busyView == p.viewGeneration {
		p.label(p.busy, 15, accentColor, font.Medium)
		if p.interrupt != nil {
			p.button(g, "stop", "Stop this operation", false, true, func() {
				p.interrupt()
				p.hold = true
			})
		}
	}
	if p.refreshError != "" && (p.page == "repo" || p.page == "settings") {
		p.label("Could not refresh repository status. "+p.refreshError, 14, errorColor, font.Normal)
	}
	switch p.page {
	case "whoami":
		p.heading("Device ID")
		p.note(p.state.ID)
		p.localInvitations(g)
	case "schedule":
		p.scheduleControls(g)
	case "repo":
		p.overview(g)
	case "peers":
		p.peers(g)
	case "blobs":
		p.blobs(g)
	case "jobs":
		p.jobs(g)
	case "review":
		p.review(g)
	case "mime":
		p.mimePage(g)
	case "settings":
		p.settings(g)
	}
	if p.busy == "" {
		if time.Now().After(p.nextPoll) {
			p.refresh()
		}
		g.Execute(op.InvalidateCmd{At: p.nextPoll})
	}
}

func (p *panel) readPath() (string, error) {
	path := strings.TrimSpace(p.folder.Text())
	if !filepath.IsAbs(path) || filepath.Clean(path) == "/" {
		return "", fmt.Errorf("enter the full path of a repository folder")
	}
	return filepath.Clean(path), nil
}
func (p *panel) accessButton(g layout.Context) {
	p.button(g, "storage", "Set up storage access", false, p.busy == "", func() {
		if err := openStorageSettings(); err != nil {
			p.feedback("Open Settings → Apps → Special app access → All files access → muh-disk. "+err.Error(), true)
		}
	})
}
func counted(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}
func (p *panel) overview(g layout.Context) {
	p.note(strings.Join([]string{p.state.Name, counted(len(p.state.Peers), "peer"), counted(len(p.state.Blobs), "media file")}, "  ·  "))

	if len(p.state.Pending) > 0 {
		p.note("Pending: " + strings.Join(p.state.Pending, ", "))
	}
	if p.current.retrying() {
		p.button(g, "stop-retries", "Stop background retries", false, true, func() {
			p.hold = true
			p.current.stopRetries()
			p.feedback("Queued work is saved. Resume it here when ready.", false)
		})
	} else if p.hold && p.current.repo.HasBackgroundWork() {
		p.button(g, "start-retries", "Resume queued work", false, p.busy == "", p.resumeWork)
	}
	if issue := p.current.backgroundIssue(); issue != "" {
		p.label(issue, 14, errorColor, font.Normal)
	} else if p.state.LastError != "" {
		p.label(p.state.LastError, 14, errorColor, font.Normal)
	}
	p.button(g, "review", "Status and commit", true, p.busy == "", func() { p.enterPage("review", "repo"); p.run("Checking local changes…", false, "repo", "review") })
	p.act(g, "sync", "Sync metadata with peers", false, true, "repo", "sync")
	p.act(g, "fetch", "Fetch metadata from peers", false, true, "repo", "fetch")
	p.act(g, "publish", "Push metadata to peers", false, true, "repo", "push")
	p.nav(g, "blobs", "Receive files")
	p.nav(g, "jobs", "Repository jobs")
	p.nav(g, "peers", "Manage peers")
	p.nav(g, "whoami", "Whoami · identity and addresses")
	p.nav(g, "settings", "Repository settings")
	for _, task := range p.state.Pending {
		if id, ok := strings.CutPrefix(task, "resolve "); ok {
			p.heading("Integration conflict")
			p.note("Tap Sync metadata with peers to retry. If changes still conflict, choose which version to keep from " + id + ".")
			p.act(g, "ours-"+id, "Keep local version", false, true, "repo", "resolve", id, "local")
			p.act(g, "theirs-"+id, "Keep peer version", false, true, "repo", "resolve", id, "peer")
		}
	}
}
func (p *panel) peers(g layout.Context) {
	_, listenerError, _ := p.repos().info(p.state.Root)
	if listenerError != "" {
		p.label(listenerError, 14, errorColor, font.Normal)
		p.note("Open Manage repos to see listener options for this folder.")
	}
	p.heading("Add a peer")
	p.note("This repository trusts " + counted(len(p.state.Peers), "peer") + ". Add each device here using its own address.")
	p.field("Peer’s IP or pairing address", "192.168.1.20", &p.peer)
	input := strings.TrimSpace(p.peer.Text())
	if p.probeText != input {
		p.foundPeer = ""
	}
	if p.foundPeer != "" {
		_, id, _ := strings.Cut(p.foundPeer, "#")
		p.note("Compare this ID with the device ID on the peer’s screen.")
		p.note(id)
		p.button(g, "trust", "Trust this peer", true, p.busy == "", func() {
			p.run("Pairing peer…", true, "peer", "pair", p.foundPeer)
		})
	} else {
		label := "Find peer"
		fullInvite := strings.Contains(input, "#")
		if fullInvite {
			label = "Trust this pairing address"
		}
		p.button(g, "pair", label, true, p.busy == "" && input != "", func() {
			if fullInvite {
				p.run("Pairing peer…", true, "peer", "pair", input)
				return
			}
			p.findPeer(input)
		})
	}
	p.heading("This device")
	p.note("Device ID · " + p.state.ID)
	if listenerError == "" {
		p.localInvitations(g)
	}
	p.heading("Peers trusted by this repository")
	if len(p.state.Peers) == 0 {
		p.note("No peers paired with this repository yet.")
	}
	for _, peer := range p.state.Peers {
		p.label(peer.Address, 16, textColor, font.Medium)
		p.note(peer.ID)
		p.button(g, "history-"+peer.ID, "History options", false, p.busy == "", func() {
			if p.historyPeer == peer.ID {
				p.historyPeer = ""
			} else {
				p.historyPeer = peer.ID
			}
			p.resetPeer = ""
		})
		if p.historyPeer == peer.ID {
			p.note("Use this peer’s most recently fetched history.")
			p.act(g, "rebase-"+peer.ID, "Rebase local commits onto peer", false, true, "repo", "rebase", peer.ID)
			if p.resetPeer == peer.ID {
				p.note("Reset this repository to the fetched history from " + peer.Address + "? This changes the checked-out files and branch. The current commit is saved under a recovery ref.")
				p.button(g, "reset-confirm-"+peer.ID, "Confirm reset", false, p.busy == "", func() {
					p.resetPeer = ""
					p.run("Resetting to peer history…", true, "repo", "reset", peer.ID)
				})
				p.button(g, "reset-back-"+peer.ID, "Keep current history", false, true, func() { p.resetPeer = "" })
			} else {
				p.button(g, "reset-"+peer.ID, "Reset to peer history…", false, p.busy == "", func() { p.resetPeer = peer.ID })
			}
		}
		p.act(g, "rm-"+peer.ID, "Remove "+peer.Address, false, false, "peer", "remove", peer.ID)
	}
}
func (p *panel) localInvitations(g layout.Context) {
	p.note(p.state.Name + " · On the other device, open its repository and add this pairing address.")
	addrs := p.state.Invitations
	if len(addrs) == 0 {
		if time.Now().After(p.localRefresh) {
			p.localRefresh = time.Now().Add(12 * time.Second)
			p.localAddresses, _ = lanAddresses()
		}
		for _, ip := range p.localAddresses {
			addrs = append(addrs, net.JoinHostPort(ip, strconv.Itoa(p.state.Port))+"#"+p.state.ID)
		}
	}
	if len(addrs) == 0 {
		p.note("Connect to your local network to see this device’s pairing address.")
	} else if len(addrs) > 1 {
		p.note("These are addresses for the same device. Choose one on the network you share with the peer.")
	}
	for _, invite := range addrs {
		addr, _, _ := strings.Cut(invite, "#")
		p.button(g, "copy-"+invite, "Copy invitation · "+addr, false, true, func() {
			g.Execute(clipboard.WriteCmd{Type: "text/plain", Data: io.NopCloser(strings.NewReader(invite))})
			p.feedback("Pairing address copied.", false)
		})
	}
}

func (p *panel) findPeer(input string) {
	address := input
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(strings.Trim(input, "[]"), strconv.Itoa(engine.DefaultPort))
	}
	s := p.current
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	p.busy, p.interrupt = "Checking peer identity…", cancel
	deliver := p.foregroundResult(s.root)
	go func() {
		defer cancel()
		id, err := content.Probe(ctx, address)
		r := outcome{session: s, err: err}
		if err == nil {
			r.foundPeer, r.probeText = address+"#"+id, input
			r.text = "Peer found at " + address
		}
		deliver(r)
	}()
}

func (p *panel) clearDecisions() {
	p.choices = nil
	p.reviewLines = nil
	p.reviewed = false
	p.removals = nil
	p.removeArmed = ""
	p.preparedRemoval = nil
}

// A file list can contain thousands of paths. Only visible rows need widgets.
func (p *panel) fileButton(id, label string, clicked func()) {
	p.rows = append(p.rows, func(g layout.Context) layout.Dimensions {
		click := p.buttons[id]
		if click == nil {
			click = new(widget.Clickable)
			p.buttons[id] = click
		}
		if p.busy != "" {
			g = g.Disabled()
		}
		if click.Clicked(g) {
			clicked()
			p.window.Invalidate()
		}
		style := material.Button(p.theme, click, label)
		style.Background, style.Color = buttonColor, textColor
		style.TextSize = 15
		return style.Layout(g)
	})
}

func (p *panel) removableFile(g layout.Context, label, path string) {
	p.fileButton("review-file-"+path, label, func() { p.localRemoval(path, false) })
	if p.removeArmed == path {
		p.note("Permanently delete " + path + " from this device? Changes stored only here will be lost. Other devices keep their copies.")
		p.button(g, "confirm-local-"+path, "Delete from this device", true, p.busy == "", func() { p.localRemoval(path, true) })
		p.button(g, "cancel-local-"+path, "Keep file", false, p.busy == "", func() { p.removeArmed = ""; p.preparedRemoval = nil })
	}
}
func (p *panel) review(g layout.Context) {
	if len(p.removals) > 0 {
		p.note("Tap a file to delete its local copy.")
	}
	for _, line := range p.reviewLines {
		kind, path, _ := strings.Cut(line, "\t")
		label := kind + " · " + path
		if _, ok := p.removals[path]; ok {
			p.removableFile(g, label, path)
		} else {
			p.note(label)
		}
	}
	if p.reviewed && len(p.choices) == 0 && len(p.reviewLines) == 0 {
		p.note("No local file changes.")
	}
	if len(p.choices) > 0 {
		p.note("Select any missing files to mark deleted and any restored files to add back.")
		bulk := func(id, label string, selected bool) layout.Widget {
			return p.buttonWidget(g, id, label, false, p.busy == "", func() {
				for _, d := range p.choices {
					d.selected.Value = selected
				}
			})
		}
		selectAll := bulk("review-select-all", "Select all", true)
		clearAll := bulk("review-clear-all", "Clear all", false)
		p.rows = append(p.rows, func(g layout.Context) layout.Dimensions {
			return layout.Flex{}.Layout(g, layout.Flexed(1, selectAll), layout.Rigid(layout.Spacer{Width: 8}.Layout), layout.Flexed(1, clearAll))
		})
	}
	for _, d := range p.choices {
		action := "Record deletion in repository ·"
		if d.flag == "--restore" {
			action = "Restore in repository ·"
		}
		check := material.CheckBox(p.theme, &d.selected, action+" "+d.path)
		p.rows = append(p.rows, func(g layout.Context) layout.Dimensions {
			if p.busy != "" {
				g = g.Disabled()
			}
			return check.Layout(g)
		})
		if _, ok := p.removals[d.path]; ok {
			p.removableFile(g, "Delete local copy…", d.path)
		}
	}
	submit := func(action, label string) {
		var deletes, restores []string
		for _, d := range p.choices {
			if d.selected.Value {
				if d.flag == "--delete" {
					deletes = append(deletes, d.path)
				} else {
					restores = append(restores, d.path)
				}
			}
		}
		if p.queueButton(p.current, label, engine.WorkRequest{Action: action, Deletes: deletes, Restores: restores}) {
			p.clearDecisions()
			p.goTo("repo")
		}
	}
	p.button(g, "commit-and-receive", "Commit and receive missing files", true, p.busy == "" && p.reviewed, func() { submit("commit and receive", "Commit and receive") })
	p.button(g, "commit", "Commit reviewed changes", false, p.busy == "" && p.reviewed, func() { submit("commit", "Commit") })
	p.act(g, "review-again", "Refresh review", false, false, "repo", "review")
}
func (p *panel) selectBlobTag(tag string) {
	p.blobTag = tag
	p.listedBlobs = nil
	p.blobsLoaded = false
	p.refreshError = ""
	p.nextPoll = time.Time{}
}

func (p *panel) blobs(g layout.Context) {
	pending := p.blobTag == "pending"
	label, action, toggle, next := "Receive pending", "pull pending", "Show all files", "all"
	if !pending {
		label, action, toggle, next = "Receive all", "pull", "Show pending files", "pending"
	}
	queue := func(label string, selectors ...string) {
		p.queueButton(p.current, label, engine.WorkRequest{Action: action, Selectors: selectors})
	}
	p.button(g, "receive-bulk", label, true, p.busy == "" && len(p.listedBlobs) > 0, func() { queue(label) })
	p.button(g, "blob-filter", toggle, false, true, func() { p.selectBlobTag(next) })
	p.nav(g, "jobs", "Repository jobs")
	p.disclosure(g, "pattern", "Receive by filename pattern", "Hide filename pattern", &p.showPattern)
	if p.showPattern {
		p.field("Filename pattern", "*.jpg", &p.receivePattern)
		p.note("*.jpg matches names in any folder. Use photos/*.jpg for files directly in photos.")
		pattern := p.receivePattern.Text()
		p.button(g, "receive-matches", "Receive matching files", false, p.busy == "" && pattern != "" && len(p.listedBlobs) > 0, func() { queue("Receive matching files", pattern) })
	}
	heading := "Pending files"
	if !pending {
		heading = "All files"
	}
	p.heading(heading)
	switch {
	case p.refreshError != "":
		p.label(p.refreshError, 14, errorColor, font.Normal)
	case !p.blobsLoaded:
		p.note("Checking files…")
	case len(p.listedBlobs) == 0 && pending:
		p.note("No files pending on this device.")
	case len(p.listedBlobs) == 0:
		p.note("No committed blobs. Sync metadata to check your peers.")
	default:
		for _, b := range p.listedBlobs {
			p.fileButton("receive-"+b.Path, b.Path+" · "+formatSize(b.Size), func() { queue("Receive "+b.Path, b.Path) })
		}
	}
}

func (p *panel) localStorage(g layout.Context) {
	if len(p.state.LocalFiles) > 0 {
		p.disclosure(g, "local-storage", "Show local storage", "Hide local storage", &p.showStorage)
		if !p.showStorage {
			return
		}
		for _, file := range p.state.LocalFiles {
			p.label(file.Path, 16, textColor, font.Medium)
			p.note(file.CID)
			if !file.ExpiredAt.IsZero() {
				p.note("Local copy removed · " + formatLocalTime(file.ExpiredAt))
			}
			if !file.Pulled && file.ExpiredAt.IsZero() && !file.StagedAt.IsZero() {
				switch ttl := p.state.Rules.OriginalTTL; {
				case ttl < 0:
					p.note("Local retention · eligible for immediate cleanup")
				case ttl > 0:
					p.note("Local retention deadline · " + formatLocalTime(file.StagedAt.Add(ttl)))
				}
			}
			if file.Released {
				p.note("Staged copy released")
			} else if !file.StagedAt.IsZero() {
				p.note("Staged for delivery · " + formatLocalTime(file.StagedAt))
			}
		}
	}
}
func (p *panel) jobs(g layout.Context) {
	now := time.Now()
	if !now.Before(p.nextJobPoll) {
		p.state.Jobs = p.current.repo.RepositoryJobs()
		p.nextJobPoll = now.Add(time.Second)
	}
	g.Execute(op.InvalidateCmd{At: p.nextJobPoll})
	jobs := p.state.Jobs
	p.note(engine.JobSummary(jobs))
	if len(jobs) == 0 {
		return
	}
	filter := p.jobFilter
	if filter == "" {
		filter = "unfinished"
	}
	p.disclosure(g, "job-filter", "Filter · "+filter, "Close filter", &p.jobFilterOpen)
	if p.jobFilterOpen {
		for _, tag := range engine.JobFilters() {
			p.button(g, "filter-"+tag, tag, filter == tag, true, func() { p.jobFilter = tag; p.jobFilterOpen = false })
		}
	}
	found := false
	for _, j := range jobs {
		if !j.MatchesTag(filter) {
			continue
		}
		found = true
		if j.Metadata != "" {
			p.label(j.Name()+" · "+j.State, 16, textColor, font.Medium)
			if detail := j.Detail(); detail != "" {
				p.note(detail)
			}
		} else {
			p.transferRow(g, p.current, j)
		}
	}
	if !found {
		p.note("No matching jobs.")
	}

}
func (p *panel) transferRow(g layout.Context, s *session, j engine.Job) {
	p.label(j.Path, 16, textColor, font.Medium)
	switch j.State {
	case "transferring":
		switch j.TransferPhase {
		case "checking":
			p.note("Checking local files")
		case "receiving":
			p.note("Receiving · " + formatSize(j.ReceivedBytes) + " of " + formatSize(j.Size))
			if j.Size > 0 {
				bar := material.ProgressBar(p.theme, float32(j.ReceivedBytes)/float32(j.Size))
				p.rows = append(p.rows, bar.Layout)
			}
		case "verifying":
			p.note("Verifying received file")
		case "finalizing":
			p.note("Saving file and delivery status")
		default:
			p.note("Starting transfer")
		}
	case "received":
		label := "Received · " + j.ACKDetail()
		if !j.ACKKnown && !j.Acknowledged && s == p.current && p.hasLocalReceipt(j.Path, j.CID, j.Size) {
			label = "Received · delivery ACK on record"
		}
		p.note(label)
	case "waiting":
		if s.retrying() {
			p.note("Waiting for retry")
		} else {
			p.note("Waiting")
		}
	case "queued":
		p.note("Queued")
	case "paused":
		p.note("Paused")
	case "cancelled":
		p.note("Cancelled")
	default:
		p.note(j.State)
	}
	if j.Error != "" {
		p.label(j.Error, 14, errorColor, font.Normal)
	}
	control := func(action, label string, background bool) {
		id := action + "-" + s.root + "\x00" + j.Path
		p.button(g, id, label, false, p.busy == "", func() {
			if s == p.current {
				p.hold = false
			}
			p.runFor(s, label, background, "job", action, j.Path)
		})
	}
	switch j.State {
	case "paused", "cancelled":
		control("resume", "Resume transfer", true)
	case "waiting", "queued", "transferring":
		control("retry", "Retry transfer", true)
		control("pause", "Pause transfer", false)
		control("cancel", "Cancel transfer", false)
	}
}

func formatLocalTime(t time.Time) string { return t.Local().Format("2 Jan 2006, 15:04 MST") }

func formatSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}
func (p *panel) settings(g layout.Context) {
	p.note("Metadata format · " + p.state.MetadataFormat)
	p.nav(g, "schedule", "Daily schedule")
	p.mimeLink(g)
	p.field("This device’s name", "phone", &p.device)

	p.retentionForm(g)
	p.field("Blob size threshold in bytes", "8388608", &p.threshold)
	p.button(g, "save-rules", "Save repository settings", true, p.busy == "", func() {
		ttl, ok := p.ttlValue()
		if !ok {
			return
		}
		args := []string{"repo", "update", "--device", strings.TrimSpace(p.device.Text()), "--original-ttl", ttl}
		if value := strings.TrimSpace(p.threshold.Text()); value != "" {
			args = append(args, "--min-bytes", value)
		}
		p.run("Saving repository settings…", false, args...)
	})
	p.field("Listen port", "auto", &p.port)
	portText := strings.TrimSpace(p.port.Text())
	p.button(g, "save-port", "Change listen port", false, p.busy == "" && portText != strconv.Itoa(p.state.Port), func() {
		port := 0
		if portText != "auto" {
			n, err := strconv.Atoi(portText)
			if err != nil || n < 1 || n > 65535 {
				p.feedback("Enter auto or a port between 1 and 65535.", true)
				return
			}
			port = n
		}
		p.repairPort(p.state.Root, port)
	})
	p.localStorage(g)
	p.heading("Repository")
	p.button(g, "close", "Deselect repository", false, p.busy == "", func() { p.closeRepo() })
	if p.deleteArmed {
		p.note("Detach this folder from muh-disk? Files and Git history stay in the folder.")
		p.act(g, "detach-confirm", "Confirm detach", false, false, "repo", "delete")
		p.button(g, "detach-back", "Keep repository", false, true, func() { p.deleteArmed = false })
	} else {
		p.button(g, "detach", "Detach repository", false, p.busy == "", func() { p.deleteArmed = true })
	}
}

func (p *panel) androidSettings(g layout.Context) {
	p.heading("Android")
	p.accessButton(g)
	p.button(g, "notify", "Enable transfer notifications", false, true, func() {
		if err := notificationSettings(p.view); err != nil {
			p.feedback(err.Error(), true)
		} else {
			p.feedback("Notification access can also be changed in Android app settings.", false)
		}
	})
}
