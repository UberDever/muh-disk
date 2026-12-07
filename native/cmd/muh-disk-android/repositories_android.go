package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gioui.org/font"
	"gioui.org/layout"
)

func (p *panel) home(g layout.Context) {
	switch p.page {
	case "create":
		p.title("Create repository")
	case "open":
		p.title("Open existing folder")
	default:
		p.title("Repositories")
	}
	if p.message != "" {
		c := accentColor
		if p.failed {
			c = errorColor
		}
		p.label(p.message, 15, c, font.Normal)
	}
	if p.busy != "" && p.viewGeneration == p.busyView {
		p.note(p.busy)
	}
	if p.page == "create" || p.page == "open" {
		p.repositoryForm(g)
		return
	}
	p.daemonControls(g)
	p.button(g, "new-repository", "Create repository", true, p.busy == "", func() {
		root := p.defaultFolder
		for i := 2; root != "" && slices.Contains(p.locations.Folders, root); i++ {
			root = fmt.Sprintf("%s-%d", p.defaultFolder, i)
		}
		p.folder.SetText(root)
		p.device.SetText("phone")
		p.port.SetText("")
		p.setRetentionMode(0)
		p.message, p.failed = "", false
		p.goTo("create")
	})
	p.button(g, "open-folder", "Open existing folder", false, p.busy == "", func() {
		p.folder.SetText(p.defaultFolder)
		p.message, p.failed = "", false
		p.goTo("open")
	})
	for _, root := range p.locations.Folders {
		selected := p.current != nil && root == p.state.Root
		port, problem, serving := p.repos().info(root)
		name := filepath.Base(root)
		p.label(name, 19, textColor, font.SemiBold)
		p.note(root)
		state := "Opening repository…"
		switch {
		case serving:
			state = fmt.Sprintf("Serving on port %d", port)
		case problem != "":
			state = "Unavailable"
		case p.repos().listenersPaused():
			state = "Listener stopped"
		case port > 0:
			state = fmt.Sprintf("Starting listener on port %d", port)
		}
		if selected {
			state = "Selected · " + state
		}
		p.note(state)
		if problem != "" {
			p.label(problem, 14, errorColor, font.Normal)
		}
		label := "Open " + name
		if selected {
			label = "Return to " + name
		}
		p.button(g, "folder-"+root, label, false, p.busy == "", func() {
			if selected {
				p.goTo("repo")
			} else {
				p.open(root, "", 0, false)
			}
		})
		if problem != "" && port > 0 {
			p.button(g, "port-"+root, "Assign a free port", false, p.busy == "", func() { p.repairPort(root, 0) })
			p.note("After changing the port, share the new pairing address with peers.")
		} else if problem != "" {
			p.button(g, "forget-"+root, "Forget unavailable folder", false, p.busy == "", func() { p.forget(root) })
		}
	}
}

func (p *panel) repositoryForm(g layout.Context) {
	create := p.page == "create"
	p.field("Repository folder", "/storage/emulated/0/Documents/muh-disk", &p.folder)
	if create {
		p.field("This device’s name", "phone", &p.device)
		p.field("Listen port (optional)", "Auto", &p.port)
		p.retentionForm(g)
	}
	label := "Open repository"
	if create {
		label = "Create repository"
	}
	p.button(g, "submit-"+p.page, label, true, p.busy == "", func() {
		root, err := p.readPath()
		if err != nil {
			p.message, p.failed = err.Error(), true
			return
		}
		var port int
		if create {
			if slices.Contains(p.locations.Folders, root) {
				p.message, p.failed = "This folder is already listed in Repositories. Choose a new folder or open the existing repository.", true
				return
			}
			if input := strings.TrimSpace(p.port.Text()); input != "" {
				port, err = strconv.Atoi(input)
				if err != nil || port < 1 || port > 65535 {
					p.message, p.failed = "Leave the port empty for Auto or enter a number between 1 and 65535.", true
					return
				}
			}
		}
		p.open(root, strings.TrimSpace(p.device.Text()), port, create)
	})
	p.heading("Storage access")
	p.note("On GrapheneOS, choose Storage Scopes and add your repository folder. On Android, allow all files access for muh-disk.")
	p.accessButton(g)
}
