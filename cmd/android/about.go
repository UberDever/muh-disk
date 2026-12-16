//go:build android

package main

import (
	"slices"
	"strings"

	"gioui.org/layout"
	"gioui.org/widget/material"
)

const projectURL = "https://github.com/UberDever/muh-disk"

type notice struct {
	title, text string
}

func (p *panel) aboutRows() {
	p.rows = append(p.rows, material.H6(p.th, "muh disk · "+versionName).Layout)
	p.label("Sync files directly between your devices over Wi-Fi.")
	p.label("GNU General Public License v3.0 · No warranty")
	p.tiles(navTile("licenses", "Open-source licenses", licenseVisual, func() {
		p.goTo("Open-source licenses")
	}))
	p.label(projectURL)
	p.rows = append(p.rows, func(g G) D {
		return p.copyButton(g, "copy-source", "Copy source link", projectURL)
	})
}

var sortedLicenses = func() []notice {
	items := slices.Clone(licenses)
	// Keep the app license first, followed by components in alphabetical order.
	slices.SortFunc(items[1:], func(a, b notice) int {
		return strings.Compare(strings.ToLower(a.title), strings.ToLower(b.title))
	})
	return items
}()

func (p *panel) licenseRows() {
	for _, item := range sortedLicenses {
		p.navButton("license/"+item.title, item.title, func() {
			p.goTo("License")
			p.license = item
			p.licenseLines = strings.Split(strings.TrimSpace(item.text), "\n")
		})
	}
}

// Lay out only the visible lines. The libgit2 notices alone exceed 1,400 lines.
func (p *panel) licenseReader(g G) D {
	lines, item := p.licenseLines, p.license
	return material.List(p.th, &p.list).Layout(g, 1+len(lines), func(g G, i int) D {
		if i == 0 {
			return layout.Inset{Bottom: 10}.Layout(g, func(g G) D {
				return p.copyButton(g, "copy-license", "Copy license text", item.text)
			})
		}
		line := strings.TrimSpace(lines[i-1])
		if line == "" {
			return layout.Spacer{Height: 12}.Layout(g)
		}
		return material.Body2(p.th, line).Layout(g)
	})
}
