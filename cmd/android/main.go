//go:build android

package main

import (
	"encoding/json"
	"fmt"
	"gioui.org/app"
	"gioui.org/font/gofont"
	"gioui.org/io/clipboard"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gioui.org/x/explorer"
	"github.com/UberDever/muh-disk/internal/replica"
	"image/color"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type G = layout.Context
type D = layout.Dimensions

// Use the native 0.2 colors on every screen, including the first frame.
var diskPalette = material.Palette{
	Bg:         color.NRGBA{R: 16, G: 25, B: 29, A: 255},
	Fg:         color.NRGBA{R: 235, G: 244, B: 242, A: 255},
	ContrastBg: color.NRGBA{R: 132, G: 223, B: 204, A: 255},
	ContrastFg: color.NRGBA{R: 11, G: 45, B: 41, A: 255},
}

type panel struct {
	mergeEditors                                       map[string]*widget.Editor
	mergePeer                                          map[string]string
	detached                                           map[string]string
	inviteHost                                         string
	seenRevision                                       uint64
	win                                                *app.Window
	th                                                 *material.Theme
	picker                                             *explorer.Explorer
	journal                                            *replica.Journal
	root, page                                         string
	repos                                              map[string]*replica.Repo
	current                                            *replica.Repo
	btn                                                map[string]*widget.Clickable
	selects                                            map[string]*widget.Bool
	list, logs                                         widget.List
	full, busy, loading                                bool
	completed                                          chan func()
	rows                                               []layout.Widget
	name, device, invitation, peerName, filePath, note widget.Editor
	review                                             []replica.File
	sortMode, groupMode                                int
	confirm                                            string
	refresh                                            bool
}

func main() {
	go func() {
		w := new(app.Window)
		w.Option(app.Title("muh-disk"), app.StatusColor(diskPalette.Bg), app.NavigationColor(diskPalette.Bg))
		if err := run(w); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(0)
	}()
	app.Main()
}
func run(w *app.Window) error {
	p := &panel{
		win: w, th: material.NewTheme(), picker: explorer.NewExplorer(w),
		page: "Repositories", loading: true,
		btn: make(map[string]*widget.Clickable), selects: make(map[string]*widget.Bool),
		completed: make(chan func(), 4), journal: &replica.Journal{Notify: w.Invalidate},
	}
	p.th.Shaper = text.NewShaper(text.NoSystemFonts(), text.WithCollection(gofont.Regular()))
	p.th.Palette = diskPalette
	for _, ed := range []*widget.Editor{&p.name, &p.device, &p.invitation, &p.peerName, &p.filePath} {
		ed.SingleLine = true
	}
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
			for _, r := range p.repos {
				r.Close()
			}
			return ev.Err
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
	dir, repos, detached, err := readRepositories(p.journal)
	p.completed <- func() {
		p.loading = false
		if err != nil {
			p.log("error", "Could not open repositories: "+err.Error())
			return
		}
		p.root, p.repos, p.detached = dir, repos, detached
	}
	p.win.Invalidate()
}

func readRepositories(journal *replica.Journal) (string, map[string]*replica.Repo, map[string]string, error) {
	dir, err := app.DataDir()
	if err != nil {
		return "", nil, nil, err
	}
	dir = filepath.Join(dir, "repositories")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", nil, nil, err
	}
	dirs, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, nil, err
	}
	repos := make(map[string]*replica.Repo)
	detached := make(map[string]string)
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		root := filepath.Join(dir, d.Name())
		if _, err := os.Stat(filepath.Join(root, "detached")); err == nil {
			var cfg replica.Config
			if raw, e := os.ReadFile(filepath.Join(root, "repo.json")); e == nil && json.Unmarshal(raw, &cfg) == nil {
				detached[root] = cfg.Name
			}
			continue
		}
		r, err := replica.Open(root, d.Name(), journal)
		if err != nil {
			journal.Add(root, "error", err.Error())
			continue
		}
		repos[root] = r
	}
	return dir, repos, detached, nil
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
			p.journal.Add(scope, "error", e.Error())
		}
		p.completed <- func() { p.busy = false; p.refresh = true }
		p.win.Invalidate()
	}()
}
func (p *panel) goTo(page string) {
	p.mergeEditors = map[string]*widget.Editor{}
	p.mergePeer = map[string]string{}
	p.page = page
	if page == "Peers" {
		p.inviteHost = localIP()
	}
	p.confirm = ""
	p.rows = nil
	p.list.Position = layout.Position{}
	p.selects = map[string]*widget.Bool{}
	if page == "Commit + sync" && p.current != nil {
		for _, id := range p.current.Config().Session {
			p.selects["peer/"+id] = &widget.Bool{Value: true}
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
		p.full = false
		return
	}
	if p.page == "Repositories" {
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
	b := p.click(id)
	if p.busy {
		g = g.Disabled()
	}
	if b.Clicked(g) {
		fn()
		p.win.Invalidate()
	}
	s := material.Button(p.th, b, text)
	s.TextSize = 14
	s.Inset = layout.Inset{Top: 8, Bottom: 8, Left: 12, Right: 12}
	return s.Layout(g)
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
		return layout.Flex{Alignment: layout.Middle}.Layout(g, layout.Flexed(1, material.H5(p.th, title).Layout), layout.Rigid(func(g G) D {
			if p.page == "Repositories" {
				return D{}
			}
			return p.button(g, "back", "Back", p.back)
		}))
	}), layout.Flexed(1, func(g G) D {
		p.rows = nil
		p.pageRows()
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
	limit := 200
	title, toggle := "Recent events", "Full log"
	if p.full {
		limit = 2000
		title, toggle = "Full log", "Collapse"
	}
	events := p.journal.Events(p.scope(), limit)
	return layout.Flex{Axis: layout.Vertical}.Layout(g, layout.Rigid(func(g G) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(g, layout.Flexed(1, material.Body1(p.th, title).Layout), layout.Rigid(func(g G) D {
			b := p.click("togglelog")
			if b.Clicked(g) {
				p.full = !p.full
				p.logs.Position = layout.Position{}
			}
			return material.Button(p.th, b, toggle).Layout(g)
		}))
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
			s := material.Label(p.th, unit.Sp(13), e.At.Format(clock)+repo+" · "+e.Message)
			switch e.Level {
			case "error":
				s.Color = color.NRGBA{R: 255, G: 181, B: 167, A: 255}
			case "waiting":
				s.Color = color.NRGBA{R: 245, G: 202, B: 128, A: 255}
			case "done":
				s.Color = p.th.Palette.ContrastBg
			default:
				s.Color = color.NRGBA{R: 156, G: 205, B: 242, A: 255}
			}
			return layout.Inset{Top: 3}.Layout(g, s.Layout)
		})
	}))
}
func (p *panel) reviewRefresh() {
	rev := p.current.Revision()
	if (!p.refresh && rev == p.seenRevision) || p.busy {
		return
	}
	p.refresh = false
	p.seenRevision = rev
	r := p.current
	go func() {
		files, e := r.Review()
		p.completed <- func() {
			if p.current == r {
				p.review = files
				if e != nil {
					p.log("error", e.Error())
				}
			}
		}
		p.win.Invalidate()
	}()
}
func (p *panel) pageRows() {
	r := p.current
	switch p.page {
	case "Repositories":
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
		for k := range p.repos {
			roots = append(roots, k)
		}
		sort.Slice(roots, func(i, j int) bool { return p.repos[roots[i]].Config().Name < p.repos[roots[j]].Config().Name })
		for _, k := range roots {
			repo := p.repos[k]
			p.addButton(k, repo.Config().Name, func() { p.current = repo; p.review = nil; p.goTo("Repository") })
		}
		for root, name := range p.detached {
			p.addButton("attach"+root, "Reattach "+name, func() {
				repo, e := replica.Open(root, name, p.journal)
				if e == nil {
					if e = os.Remove(filepath.Join(root, "detached")); e != nil {
						repo.Close()
					}
				}
				if e != nil {
					p.log("error", e.Error())
					return
				}
				delete(p.detached, root)
				p.repos[root] = repo
				p.current = repo
				p.goTo("Repository")
			})
		}
		p.input(&p.name, "Repository name")
		p.addButton("create", "Create repository", func() {
			name := strings.TrimSpace(p.name.Text())
			if name == "" {
				p.log("error", "Enter a repository name")
				return
			}
			root := filepath.Join(p.root, replica.RandomID())
			repo, e := replica.Open(root, name, p.journal)
			if e != nil {
				p.log("error", e.Error())
				return
			}
			p.repos[root] = repo
			p.name.SetText("")
			p.current = repo
			p.goTo("Repository")
		})
	case "Repository":
		for _, page := range []string{"Peers", "Commit + sync", "Transfers", "Repository info"} {
			p.addButton(page, page, func() {
				if page == "Repository info" {
					p.device.SetText(r.Config().Device)
				}
				p.goTo(page)
			})
		}
	case "Peers":
		c := r.Config()
		addr := p.inviteHost
		invite := net.JoinHostPort(addr, fmt.Sprint(c.Port)) + "#" + r.ID
		p.label("This replica · " + invite)
		p.rows = append(p.rows, func(g G) D {
			return p.button(g, "copy", "Copy invitation", func() {
				g.Execute(clipboard.WriteCmd{Type: "text/plain", Data: io.NopCloser(strings.NewReader(invite))})
			})
		})
		p.input(&p.peerName, "Peer name")
		p.input(&p.invitation, "Peer invitation · host:port#fingerprint")
		p.addButton("pair", "Add peer", func() {
			addr, id, ok := strings.Cut(strings.TrimSpace(p.invitation.Text()), "#")
			if !ok {
				p.log("error", "Paste the invitation from the other replica")
				return
			}
			name := strings.TrimSpace(p.peerName.Text())
			if name == "" {
				name = addr
			}
			if e := r.Peer(replica.Peer{Address: addr, ID: id, Name: name}, false); e != nil {
				p.log("error", e.Error())
				return
			}
			p.invitation.SetText("")
			p.peerName.SetText("")
		})
		for _, peer := range c.Peers {
			p.addButton(peer.ID, "Remove "+peer.Name, func() {
				if e := r.Peer(peer, true); e != nil {
					p.log("error", e.Error())
				}
			})
		}
	case "Repository info":
		c := r.Config()
		p.label(c.Name)
		p.label(r.Root)
		h, o := r.Heads()
		p.label("HEAD  " + h)
		p.label("OLD_HEAD  " + o)
		p.input(&p.device, "Device name")
		p.addButton("rename", "Save device name", func() {
			if e := r.Rename(p.device.Text()); e != nil {
				p.log("error", e.Error())
			} else {
				p.log("done", "Saved device name")
			}
		})
		p.addButton("detach", "Detach repository", func() { p.confirm = "detach" })
		if p.confirm == "detach" {
			p.label("Detach this replica? Its files stay on this device.")
			p.addButton("yes", "Confirm detach", func() {
				if e := os.WriteFile(filepath.Join(r.Root, "detached"), nil, 0600); e != nil {
					p.log("error", e.Error())
					return
				}
				p.detached[r.Root] = r.Config().Name
				r.Close()
				delete(p.repos, r.Root)
				p.current = nil
				p.goTo("Repositories")
			})
		}
	case "Commit + sync":
		p.commitRows(r)
	case "Transfers":
		p.transferRows(r)
	}
}
func localIP() string {
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	// Android can restrict interface enumeration. Ask the routing table for the source address.
	conn, e := net.Dial("udp4", "192.0.2.1:9")
	if e == nil {
		defer conn.Close()
		if a, ok := conn.LocalAddr().(*net.UDPAddr); ok && !a.IP.IsLoopback() {
			return a.IP.String()
		}
	}
	return "DEVICE-IP"
}
