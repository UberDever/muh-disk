package main

import (
	"image"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/font/gofont"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget/material"

	"github.com/UberDever/muh-disk/docs"
)

func TestGuideReader(t *testing.T) {
	var r guideReader
	var router input.Router
	var ops op.Ops
	th := material.NewTheme()
	th.Shaper = text.NewShaper(text.NoSystemFonts(), text.WithCollection(gofont.Collection()))
	th.TextSize = 17
	now := time.Now()
	size := image.Pt(330, 690)
	frame := func() {
		ops.Reset()
		now = now.Add(time.Second / 60)
		g := G{Ops: &ops, Source: router.Source(), Now: now, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(size)}
		r.layout(g, th, func(url string) error { t.Fatalf("unexpected external link %q", url); return nil })
		router.Frame(&ops)
	}
	tapAt := func(p f32.Point) {
		for _, kind := range []pointer.Kind{pointer.Press, pointer.Release} {
			router.Queue(pointer.Event{Kind: kind, Source: pointer.Touch, Position: p})
			frame()
		}
		frame()
	}
	tap := func(desc string) {
		t.Helper()
		for _, node := range router.AppendSemantics(nil) {
			if node.Desc.Description != desc {
				continue
			}
			rect := node.Desc.Bounds.Intersect(image.Rectangle{Max: size})
			if rect.Empty() {
				continue
			}
			tapAt(f32.Pt(float32(rect.Min.X+rect.Dx()/2), float32(rect.Min.Y+rect.Dy()/2)))
			return
		}
		t.Fatalf("no visible button %q at %s, %+v", desc, r.target, r.list.Position)
	}
	frame()
	frame()
	tap("Copy a folder from my PC to my phone")
	if r.target != "how-to/files-on-multiple-devices.md" {
		t.Fatal(r.target)
	}
	// Follow the inline “Files already on your phone?” link at the top left.
	for i, b := range r.page.Blocks {
		if len(b.Spans) > 0 && b.Spans[0].Target == "how-to/start-on-phone.md" {
			r.list.ScrollTo(i)
			frame()
			frame()
			tapAt(f32.Pt(12, 14))
			break
		}
	}
	if r.target != "how-to/start-on-phone.md" || !r.back() {
		t.Fatalf("inline link failed at %s", r.target)
	}
	copied := false
	for i, b := range r.page.Blocks {
		if b.Fenced {
			r.list.ScrollTo(i)
			frame()
			frame()
			tap("Copy text")
			if _, got, ok := router.WriteClipboard(); !ok || string(got) != b.Text() {
				t.Errorf("clipboard %q, want %q", got, b.Text())
			}
			copied = true
			break
		}
	}
	if !copied {
		t.Fatal("no command block found")
	}
	if !r.back() || r.target != docs.Index || r.back() {
		t.Fatal("failed to return to index")
	}
	size = image.Pt(540, 320)
	for i, b := range r.page.Blocks {
		if b.Text() == "My devices missed a scheduled sync" {
			r.list.ScrollTo(i)
			break
		}
	}
	frame()
	frame()
	pos := r.list.Position
	tap("My devices missed a scheduled sync")
	if r.page.Start == 0 || r.page.Blocks[r.page.Start].Text() != "If nothing arrived" || r.list.Position.First == 0 {
		t.Fatalf("missed section %s %+v", r.target, r.list.Position)
	}
	if !r.back() || r.list.Position != pos {
		t.Fatal("lost scroll position")
	}
	// Visit every guide at phone width, including its final rows.
	size = image.Pt(296, 460)
	index := r.page
	for _, b := range index.Blocks {
		for _, s := range b.Spans {
			if s.Target == "" || strings.Contains(s.Target, "#") {
				continue
			}
			r.show(s.Target)
			for i := 0; i < len(r.rows); i += 3 {
				r.list.ScrollTo(i)
				frame()
			}
		}
	}
}
