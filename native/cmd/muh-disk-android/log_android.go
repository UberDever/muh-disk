package main

import (
	"image/color"
	"time"

	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

func (p *panel) logRoot() string {
	switch p.page {
	case "repo", "blobs", "jobs", "peers", "whoami", "mime", "schedule", "review", "settings":
		return p.state.Root
	}
	return ""
}

func (p *panel) feedback(message string, failed bool) {
	kind := logInfo
	if failed {
		kind = logError
	}
	p.repos().events.add(p.logRoot(), kind, message)
}

func (p *panel) logPane(g layout.Context) layout.Dimensions {
	height := min(g.Dp(180), g.Constraints.Max.Y/3)
	g.Constraints.Min.Y, g.Constraints.Max.Y = height, height
	root := p.logRoot()
	if p.logScope != root {
		p.logScope = root
		p.logScroll.Position = layout.Position{}
	}
	entries := p.repos().events.list(root)
	p.logScroll.Axis = layout.Vertical
	p.logScroll.ScrollToEnd = true
	zone := p.logZone
	if zone == nil {
		zone = time.Local
	}
	return widget.Border{Width: 1, CornerRadius: 8, Color: outlineColor}.Layout(g, func(g layout.Context) layout.Dimensions {
		return layout.UniformInset(8).Layout(g, func(g layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(g,
				layout.Rigid(material.Label(p.theme, 15, "Recent events").Layout),
				layout.Flexed(1, func(g layout.Context) layout.Dimensions {
					if len(entries) == 0 {
						return material.Caption(p.theme, "No events yet").Layout(g)
					}
					return material.List(p.theme, &p.logScroll).Layout(g, len(entries), func(g layout.Context, i int) layout.Dimensions {
						e := entries[i]
						label := e.at.In(zone).Format("02 Jan 15:04:05") + " · " + string(e.kind)
						if root == "" && e.root != "" {
							label += " · " + e.root
						}
						heading := material.Label(p.theme, unit.Sp(12), label)
						heading.Font.Weight = font.SemiBold
						switch e.kind {
						case logOK:
							heading.Color = accentColor
						case logWait:
							heading.Color = color.NRGBA{R: 245, G: 202, B: 128, A: 255}
						case logError:
							heading.Color = errorColor
						default:
							heading.Color = color.NRGBA{R: 156, G: 205, B: 242, A: 255}
						}
						return layout.Inset{Top: 4, Bottom: 4, Right: 8}.Layout(g, func(g layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Vertical}.Layout(g, layout.Rigid(heading.Layout), layout.Rigid(material.Label(p.theme, 14, e.text).Layout))
						})
					})
				}))
		})
	})
}
