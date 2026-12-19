package main

import (
	"image"
	"testing"
	"time"

	"gioui.org/font/gofont"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

func TestInvitationFocusOnKeyboardResize(t *testing.T) {
	theme := material.NewTheme()
	theme.Shaper = text.NewShaper(text.NoSystemFonts(), text.WithCollection(gofont.Regular()))
	var router input.Router
	var ops op.Ops
	var viewport formViewport
	var list widget.List
	list.Axis = layout.Vertical
	label, invite := &widget.Editor{SingleLine: true}, &widget.Editor{SingleLine: true}
	frame := func(height int) {
		ops.Reset()
		g := G{Ops: &ops, Source: router.Source(), Now: time.Now(),
			Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(320, height))}
		viewport.fields = append(viewport.fields, formField{6, label}, formField{7, invite})
		viewport.prepare(g, &list)
		material.List(theme, &list).Layout(g, 9, func(g G, i int) D {
			switch i {
			case 6:
				return material.Editor(theme, label, "Device label").Layout(g)
			case 7:
				return material.Editor(theme, invite, "Device invitation").Layout(g)
			}
			return layout.Spacer{Height: 56}.Layout(g)
		})
		router.Frame(&ops)
	}
	frame(480)
	router.Source().Execute(key.FocusCmd{Tag: invite})
	frame(480)
	frame(480)
	if !router.Source().Focused(invite) {
		t.Fatal("invitation never gained focus")
	}
	for _, h := range []int{210, 180, 180} {
		frame(h)
		if !router.Source().Focused(invite) || router.TextInputState() == input.TextInputClose {
			t.Fatalf("invitation lost keyboard at height %d", h)
		}
	}
	router.Queue(key.EditEvent{Text: "192.168.0.102:37249"})
	frame(180)
	if invite.Text() != "192.168.0.102:37249" {
		t.Fatal("lost input after resize", invite.Text())
	}
}
