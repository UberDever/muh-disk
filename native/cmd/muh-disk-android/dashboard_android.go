package main

import (
	"fmt"
	"path/filepath"
	"time"

	"gioui.org/font"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"github.com/UberDever/muh-disk/native/version"
	"golang.org/x/exp/shiny/materialdesign/icons"
)

var menuIcon, _ = widget.NewIcon(icons.NavigationMenu)
var gearIcon, _ = widget.NewIcon(icons.ActionSettings)

var destinations = []struct{ page, label string }{
	{"home", "Manage repos"},
	{"transfers", "Manage transfers"},
	{"identities", "Whoami"},
	{"types", "MIME setup"},
	{"schedules", "Schedule"},
	{"daemon", "Daemon settings"},
}

func pageTitle(page string) string {
	for _, entry := range destinations {
		if page == entry.page {
			return entry.label
		}
	}
	switch page {
	case "repo":
		return "Repository"
	case "whoami":
		return "Whoami"
	case "schedule":
		return "Schedule"
	case "blobs":
		return "Files and transfers"
	case "peers":
		return "Peers"
	case "mime":
		return "Blob MIME types"
	case "settings":
		return "Repository settings"
	case "review":
		return "Review changes"
	}
	return ""
}

func (p *panel) showOutput(message string, failed bool) {
	if message == "" {
		return
	}
	c := accentColor
	if failed {
		c = errorColor
	}
	p.label(message, 15, c, font.Normal)
}

func (p *panel) feedback(message string, failed bool) {
	p.message, p.failed = message, failed
	p.lastOutput, p.lastFailed = message, failed
}

func (p *panel) enterPage(page, parent string) {
	if p.detailParents == nil {
		p.detailParents = make(map[string]string)
	}
	p.detailParents[page] = parent
	p.goTo(page)
}

func (p *panel) selectPage(root, page string) {
	if p.current != nil && p.current.ctx.Err() == nil && p.state.Root == root {
		p.enterPage(page, p.page)
	} else {
		p.open(root, "", 0, false, page, p.page)
	}
}

func (p *panel) backPage() string {
	if p.page == "home" {
		return ""
	}
	if parent := p.detailParents[p.page]; parent != "" {
		return parent
	}
	switch p.page {
	case "blobs", "peers", "review", "settings":
		return "repo"
	case "mime", "schedule":
		return "settings"
	}
	return "home"
}

func (p *panel) render(g layout.Context) {
	paint.Fill(g.Ops, backgroundColor)
	if p.menuButton.Clicked(g) {
		p.drawerOpen = !p.drawerOpen
		p.drawerScroll.Position = layout.Position{}
	}
	parent := p.backPage()
	if p.drawerOpen || parent != "" {
		if _, back := g.Event(key.Filter{Name: key.NameBack}); back {
			if p.drawerOpen {
				p.drawerOpen = false
			} else {
				p.goTo(parent)
			}
		}
	}
	layout.Flex{Axis: layout.Vertical}.Layout(g,
		layout.Rigid(func(g layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(g,
				layout.Rigid(material.IconButton(p.theme, &p.menuButton, menuIcon, "Navigation menu").Layout),
				layout.Rigid(layout.Spacer{Width: 12}.Layout),
				layout.Flexed(1, material.Label(p.theme, 18, "muh-disk "+version.Name).Layout))
		}),
		layout.Flexed(1, func(g layout.Context) layout.Dimensions {
			p.rows = p.rows[:0]
			if p.drawerOpen {
				return p.drawer(g)
			}
			if parent := p.backPage(); parent != "" {
				p.button(g, "back", "‹  "+pageTitle(parent), false, true, func() { p.goTo(parent) })
			}
			switch p.page {
			case "home", "open", "create":
				p.home(g)
			case "daemon":
				p.title(pageTitle(p.page))
				p.showOutput(p.message, p.failed)
				p.daemonControls(g)
			case "transfers", "identities", "schedules", "types":
				p.globalPage(g)
			default:
				if p.current != nil {
					p.repoPage(g)
				}
			}
			return p.layoutRows(g, &p.scroll)
		}))
}

func (p *panel) layoutRows(g layout.Context, list *widget.List) layout.Dimensions {
	list.Axis = layout.Vertical
	return layout.UniformInset(14).Layout(g, func(g layout.Context) layout.Dimensions {
		return material.List(p.theme, list).Layout(g, len(p.rows), func(g layout.Context, i int) layout.Dimensions {
			return layout.Inset{Bottom: 8}.Layout(g, p.rows[i])
		})
	})
}

func (p *panel) drawer(g layout.Context) layout.Dimensions {
	if p.dismissDrawer.Clicked(g) {
		p.drawerOpen = false
		p.window.Invalidate()
	}
	for _, d := range destinations {
		p.button(g, "menu-"+d.page, d.label, d.page == p.page, true, func() { p.goTo(d.page) })
	}
	return layout.Flex{}.Layout(g,
		layout.Rigid(func(g layout.Context) layout.Dimensions {
			g.Constraints.Max.X = min(g.Dp(300), g.Constraints.Max.X*4/5)
			g.Constraints.Min = g.Constraints.Max
			return p.layoutRows(g, &p.drawerScroll)
		}),
		layout.Flexed(1, func(g layout.Context) layout.Dimensions {
			return p.dismissDrawer.Layout(g, func(g layout.Context) layout.Dimensions { return layout.Dimensions{Size: g.Constraints.Max} })
		}))
}

func (p *panel) repositoryRow(g layout.Context, root string) {
	port, problem, serving := p.repos().info(root)
	state := "Ready to open"
	switch {
	case problem != "":
		state = "Unavailable"
	case serving:
		state = fmt.Sprintf("Serving on port %d", port)
	case p.repos().listenersPaused():
		state = "Listener stopped"
	case port > 0:
		state = fmt.Sprintf("Starting on port %d", port)
	}
	enabled := p.busy == ""
	p.button(g, "folder-"+root, filepath.Base(root)+"\n"+root+"\n"+state, false, enabled, func() { p.selectPage(root, "repo") })
	row := len(p.rows) - 1
	open := p.rows[row]
	id := "gear-" + root
	gear := p.buttons[id]
	if gear == nil {
		gear = new(widget.Clickable)
		p.buttons[id] = gear
	}
	if gear.Clicked(g) && enabled {
		p.selectPage(root, "settings")
	}
	style := material.IconButton(p.theme, gear, gearIcon, "Configure "+root)
	style.Background, style.Color = buttonColor, textColor
	p.rows[row] = func(g layout.Context) layout.Dimensions {
		if !enabled {
			g = g.Disabled()
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(g, layout.Flexed(1, open), layout.Rigid(layout.Spacer{Width: 6}.Layout), layout.Rigid(style.Layout))
	}
	if problem == "" {
		return
	}
	p.label(problem, 14, errorColor, font.Normal)
	if port > 0 {
		p.button(g, "port-"+root, "Assign a free port", false, enabled, func() { p.repairPort(root, 0) })
	} else {
		p.button(g, "forget-"+root, "Forget unavailable folder", false, enabled, func() { p.forget(root) })
	}
}

func (p *panel) globalPage(g layout.Context) {
	p.title(pageTitle(p.page))
	p.showOutput(p.message, p.failed)
	if len(p.locations.Folders) == 0 {
		p.note("Create or open a repository to get started.")
		p.button(g, "show-repos", "Manage repos", true, true, func() { p.goTo("home") })
		return
	}
	target := map[string]string{"identities": "whoami", "types": "mime", "schedules": "schedule", "transfers": "blobs"}[p.page]
	if p.page != "transfers" {
		p.note("Choose a repository.")
	}
	for _, root := range p.locations.Folders {
		p.button(g, "select-"+root, root, false, p.busy == "", func() { p.selectPage(root, target) })
		if p.page != "transfers" {
			continue
		}
		s := p.repos().get(root).session
		if s == nil {
			p.note("Repository unavailable")
			continue
		}
		jobs := s.repo.TransferJobs()
		if len(jobs) == 0 {
			p.note("No transfers")
		}
		for _, job := range jobs {
			p.transferRow(g, s, job)
		}
	}
	if p.page == "transfers" {
		g.Execute(op.InvalidateCmd{At: time.Now().Add(time.Second)})
	}
}
