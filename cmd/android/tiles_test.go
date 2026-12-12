package main

import (
	"image"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/font/gofont"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// A tap during Submit must never turn into a delayed Commit. Navigation is
// independent of repository work, including during a long scan or transfer.
func TestTileInteractionDuringSubmit(t *testing.T) {
	var busy bool
	var commits, visits int
	items := []tile{
		workTile("submit", "Submit", submitVisual, func() { busy = true }),
		workTile("commit", "Commit", commitVisual, func() { commits++ }),
		navTile("browse", "Browse", browseVisual, func() { visits++ }),
	}
	buttons := make([]widget.Clickable, len(items))
	theme := material.NewTheme()
	theme.Shaper = text.NewShaper(text.NoSystemFonts(), text.WithCollection(gofont.Regular()))

	var router input.Router
	var ops op.Ops
	now := time.Now()
	frame := func() {
		ops.Reset()
		now = now.Add(time.Second / 60)
		g := G{
			Ops: &ops, Source: router.Source(), Now: now,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(220, 320)),
		}
		var rows []layout.FlexChild
		for i, item := range items {
			rows = append(rows, layout.Rigid(func(g G) D { return item.layout(g, theme, &buttons[i], busy) }))
		}
		layout.Flex{Axis: layout.Vertical}.Layout(g, rows...)
		router.Frame(&ops)
	}
	nodes := func() []input.SemanticNode {
		t.Helper()
		var buttons []input.SemanticNode
		for _, node := range router.AppendSemantics(nil) {
			if node.Desc.Class == semantic.Button {
				buttons = append(buttons, node)
			}
		}
		if len(buttons) != len(items) {
			t.Fatalf("got %d tile buttons, want %d", len(buttons), len(items))
		}
		return buttons
	}
	touch := func(node input.SemanticNode, kind pointer.Kind) {
		bounds := node.Desc.Bounds
		point := f32.Pt(float32(bounds.Min.X+bounds.Dx()/2), float32(bounds.Min.Y+bounds.Dy()/2))
		router.Queue(pointer.Event{Kind: kind, Source: pointer.Touch, Position: point})
		frame()
	}
	tap := func(node input.SemanticNode) {
		touch(node, pointer.Press)
		touch(node, pointer.Release)
	}
	frame()
	frame()
	tap(nodes()[0])
	if !busy {
		t.Fatal("Submit did not start")
	}
	frame()
	controls := nodes()
	if !controls[1].Desc.Disabled || controls[2].Desc.Disabled {
		t.Fatalf("during Submit: Commit disabled=%t, Browse disabled=%t", controls[1].Desc.Disabled, controls[2].Desc.Disabled)
	}
	tap(controls[1])
	tap(controls[2])
	touch(controls[1], pointer.Press)
	busy = false
	frame()
	touch(controls[1], pointer.Release)
	if commits != 0 || visits != 1 {
		t.Fatalf("during Submit: %d commits and %d visits", commits, visits)
	}
	if nodes()[1].Desc.Disabled {
		t.Fatal("Commit stayed disabled after Submit")
	}
	tap(nodes()[1])
	if commits != 1 {
		t.Fatalf("after Submit: %d commits", commits)
	}
}
