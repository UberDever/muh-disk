//go:build android

package main

import (
	"image"
	"image/color"
	"slices"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"golang.org/x/exp/shiny/materialdesign/icons"
)

type tileVisual struct {
	icon       *widget.Icon
	background color.NRGBA
}

func rgb(v uint32) color.NRGBA {
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}
}

func visual(data []byte, color uint32) tileVisual {
	icon, err := widget.NewIcon(data)
	if err != nil {
		panic(err)
	}
	return tileVisual{icon, rgb(color)}
}

// Reuse the same glyph and accent wherever an action appears.
var (
	peersVisual     = visual(icons.SocialPeople, 0x006f89)
	peerVisual      = visual(icons.SocialPerson, 0x216c80)
	commitVisual    = visual(icons.ActionAssignmentTurnedIn, 0x703da0)
	transfersVisual = visual(icons.CommunicationImportExport, 0x116c4b)
	settingsVisual  = visual(icons.ActionSettings, 0x9b4900)
	repoVisual      = visual(icons.DeviceStorage, 0x235c98)
	createVisual    = visual(icons.FileCreateNewFolder, 0x176964)
	attachVisual    = visual(icons.EditorAttachFile, 0x8e3d68)
	updateVisual    = visual(icons.ActionUpdate, 0x376b91)
	accessVisual    = visual(icons.ActionLockOpen, 0x626677)
	stageVisual     = visual(icons.AVPlaylistAddCheck, 0x006c66)
	browseVisual    = visual(icons.FileFolderOpen, 0x866100)
	submitVisual    = visual(icons.NavigationCheck, 0x2e6936)
	cancelVisual    = visual(icons.NavigationClose, 0x97444e)
	syncVisual      = visual(icons.NotificationSync, 0x005c9c)
	deviceVisual    = visual(icons.HardwarePhoneAndroid, 0x374f91)
	addPeerVisual   = visual(icons.SocialPersonAdd, 0x756025)
	scheduleVisual  = visual(icons.ActionSchedule, 0x006a78)
	archiveVisual   = visual(icons.ContentArchive, 0x63418b)
	gcVisual        = visual(icons.ActionDelete, 0x91453a)
	storageVisual   = visual(icons.DeviceStorage, 0x35687c)
	networkVisual   = visual(icons.NotificationNetworkCheck, 0x526a34)
	batteryVisual   = visual(icons.DeviceBatteryChargingFull, 0x69602e)
	menuVisual      = visual(icons.NavigationMenu, 0x10191d)
	refreshVisual   = visual(icons.NavigationRefresh, 0x34434a)
	sortVisual      = visual(icons.ContentSort, 0x34434a)
	moreVisual      = visual(icons.NavigationMoreHoriz, 0x34434a)
	saveVisual      = visual(icons.ContentSave, 0x166a62)
)

type tile struct {
	id, label string
	style     tileVisual
	action    func()
}

func iconAt(g G, icon *widget.Icon, size unit.Dp) D {
	n := min(g.Dp(size), g.Constraints.Max.X, g.Constraints.Max.Y)
	g.Constraints = layout.Exact(image.Pt(n, n))
	return icon.Layout(g, rgb(0xffffff))
}

func (p *panel) iconButton(g G, id, label string, v tileVisual, fn func()) D {
	button := p.click(id)
	if button.Clicked(g) {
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
					return p.actionTile(g, row[i])
				}))
			}
			return layout.Flex{Gap: g.Dp(6)}.Layout(g, children...)
		})
	}
}

func (p *panel) actionTile(g G, t tile) D {
	button := p.click(t.id)
	if button.Clicked(g) {
		t.action()
		g.Execute(op.InvalidateCmd{})
	}
	// The square corners, large monochrome glyph and lower-left caption
	// are shared between the repository tiles and primary action tiles.
	g.Constraints.Min.Y = min(g.Constraints.Max.Y, max(g.Dp(94), g.Sp(90)))
	g.Constraints.Max.Y = g.Constraints.Min.Y
	style := material.ButtonLayout(p.th, button)
	style.Background, style.CornerRadius = t.style.background, 0
	return style.Layout(g, func(g G) D {
		g.Constraints.Min = g.Constraints.Max
		return layout.Inset{Top: 7, Bottom: 6, Left: 9, Right: 9}.Layout(g, func(g G) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(g,
				layout.Flexed(1, func(g G) D { return layout.Center.Layout(g, func(g G) D { return iconAt(g, t.style.icon, 33) }) }),
				layout.Rigid(func(g G) D {
					label := material.Body2(p.th, t.label)
					label.Color, label.MaxLines = rgb(0xffffff), 2
					return label.Layout(g)
				}),
			)
		})
	})
}

// Give adjacent peers and repositories different accents while preserving
// their common destination glyph.
func indexedVisual(base tileVisual, index int) tileVisual {
	if index > 0 {
		// Coprime cycles spread adjacent items through the dark color range
		// while keeping white text legible.
		base.background = color.NRGBA{
			R: uint8(36 + (47*index)%103),
			G: uint8(45 + (31*index)%79),
			B: uint8(50 + (59*index)%97),
			A: 255,
		}
	}
	return base
}

func (p *panel) primary(id, label string, style tileVisual, action func()) {
	p.tiles(tile{id, label, style, action})
}
