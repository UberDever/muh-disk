package main

import "gioui.org/widget"

type formField struct {
	row    int
	editor *widget.Editor
}

type formViewport struct {
	height int
	fields []formField
}

func (v *formViewport) prepare(g G, list *widget.List) {
	// A lazy list stops registering offscreen editors. When the IME shrinks
	// the viewport, keep the focused editor in this frame or Gio closes the IME.
	if g.Constraints.Max.Y < v.height {
		for _, field := range v.fields {
			if g.Focused(field.editor) {
				list.ScrollTo(field.row)
				break
			}
		}
	}
	v.height = g.Constraints.Max.Y
	clear(v.fields)
	v.fields = v.fields[:0]
}
