package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gioui.org/layout"
)

func (p *panel) home(g layout.Context) {
	switch p.page {
	case "create":
		p.title("Create repository")
	case "open":
		p.title("Open existing folder")
	default:
		p.heading("Last output")
		if p.lastOutput == "" {
			p.note("No command output yet.")
		} else {
			p.showOutput(p.lastOutput, p.lastFailed)
		}
	}
	if p.page != "home" {
		p.showOutput(p.message, p.failed)
	}
	if p.busy != "" && p.viewGeneration == p.busyView {
		p.note(p.busy)
	}
	if p.page == "create" || p.page == "open" {
		p.repositoryForm(g)
		return
	}
	p.heading("Repositories")
	if len(p.locations.Folders) == 0 {
		p.note("No repositories yet.")
	}
	for _, root := range p.locations.Folders {
		p.repositoryRow(g, root)
	}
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
			p.feedback(err.Error(), true)
			return
		}
		var port int
		if create {
			if slices.Contains(p.locations.Folders, root) {
				p.feedback("This folder is already listed in Repositories. Choose a new folder or open the existing repository.", true)
				return
			}
			if input := strings.TrimSpace(p.port.Text()); input != "" {
				port, err = strconv.Atoi(input)
				if err != nil || port < 1 || port > 65535 {
					p.feedback("Leave the port empty for Auto or enter a number between 1 and 65535.", true)
					return
				}
			}
		}
		p.open(root, strings.TrimSpace(p.device.Text()), port, create, "repo", "home")
	})
	p.heading("Storage access")
	p.note("On GrapheneOS, choose Storage Scopes and add your repository folder. On Android, allow all files access for muh-disk.")
	p.accessButton(g)
}
