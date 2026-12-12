//go:build android

package main

import (
	"slices"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget/material"
)

func (p *panel) iconButton(g G, id, label string, v tileVisual, fn func()) D {
	button := p.click(id)
	if button.Clicked(g) && g.Enabled() {
		fn()
		g.Execute(op.InvalidateCmd{})
	}
	style := material.IconButton(p.th, button, v.icon, label)
	style.Color, style.Background = rgb(0xffffff), v.background
	style.Inset = layout.UniformInset(11)
	style.Size = 22
	return style.Layout(g)
}

// Chunking actions into list rows keeps scrolling lazy. Empty cells retain
// their share of the row so the final tile has the same width as its peers.
func (p *panel) tiles(items ...tile) {
	columns := max(1, min(p.columns, p.gridLimit))
	for row := range slices.Chunk(items, columns) {
		p.rows = append(p.rows, func(g G) D {
			children := make([]layout.FlexChild, 0, columns)
			for i := range columns {
				children = append(children, layout.Flexed(1, func(g G) D {
					if i >= len(row) {
						return D{}
					}
					t := row[i]
					return t.layout(g, p.th, p.click(t.id), p.busy)
				}))
			}
			return layout.Flex{Gap: g.Dp(6)}.Layout(g, children...)
		})
	}
}

func (p *panel) primary(id, label string, style tileVisual, action func()) {
	p.tiles(workTile(id, label, style, action))
}
