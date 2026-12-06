package main

import (
	"fmt"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"example.org/muh-disk/storage-probe/engine"
	"gioui.org/app"
	"gioui.org/font/gofont"
	"gioui.org/io/clipboard"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

func main() {
	go func() { w := new(app.Window); w.Option(app.Title("Storage Probe")); display(w); os.Exit(0) }()
	app.Main()
}

type panel struct {
	scope, run, recover, interrupt, copy, location widget.Clickable
	parent                                         widget.Editor
	scroll                                         widget.List
	theme                                          *material.Theme
	armed, editing, busy                           bool
	volume, report, status                         string
	results                                        chan string
}

func display(w *app.Window) {
	p := panel{theme: material.NewTheme(), results: make(chan string, 1)}
	p.theme.Shaper = text.NewShaper(text.WithCollection(gofont.Collection()))
	p.theme.Palette.Fg = color.NRGBA{R: 25, G: 40, B: 50, A: 255}
	p.theme.Palette.ContrastBg = color.NRGBA{R: 19, G: 90, B: 92, A: 255}
	p.scroll.Axis = layout.Vertical
	p.parent.SingleLine = true
	p.parent.SetText("Documents")
	var ops op.Ops
	for {
		switch ev := w.Event().(type) {
		case app.DestroyEvent:
			return
		case app.FrameEvent:
			gtx := app.NewContext(&ops, ev)
			if p.volume == "" {
				path, err := sharedVolume()
				if err != nil {
					p.status = err.Error()
				} else {
					p.volume = path
				}
			}
			select {
			case msg := <-p.results:
				p.report = msg
				p.busy = false
				p.status = ""
			default:
			}
			p.draw(gtx, w)
			ev.Frame(gtx.Ops)
		}
	}
}
func (p *panel) base() (string, error) {
	parent := p.parent.Text()
	if !filepath.IsAbs(p.volume) || !filepath.IsLocal(parent) {
		return "", fmt.Errorf("enter a folder relative to internal storage, such as Documents")
	}
	return filepath.Join(p.volume, parent, "MuhDisk-Storage-Probe"), nil
}
func (p *panel) start(w *app.Window, action string) {
	if p.busy {
		return
	}
	base, err := p.base()
	if err != nil {
		p.status = err.Error()
		return
	}
	p.busy = true
	p.armed = false
	p.report = ""
	p.status = "Testing shared storage…"
	go func() {
		var report engine.Report
		if action == "recover" {
			report = engine.Recover(base)
		} else {
			var checkpoint bool
			report, checkpoint = engine.Run(base, action == "crash")
			if checkpoint {
				// Kill this application only, after both staged files and the marker are synced.
				if e := syscall.Kill(os.Getpid(), syscall.SIGKILL); e != nil {
					report.Lines = append(report.Lines, "FAIL · close app: "+e.Error())
				}
			}
		}
		p.results <- report.String()
		w.Invalidate()
	}()
}
func (p *panel) draw(gtx layout.Context, w *app.Window) {
	paint.Fill(gtx.Ops, color.NRGBA{R: 246, G: 248, B: 246, A: 255})
	for !p.busy && p.scope.Clicked(gtx) {
		if err := openStorageSettings(); err != nil {
			p.status = "Could not open Settings. Go to Settings → Apps → Special app access → All files access → Storage Probe. " + err.Error()
		}
	}
	for !p.busy && p.location.Clicked(gtx) {
		p.editing = !p.editing
	}
	for p.run.Clicked(gtx) {
		p.start(w, "run")
	}
	for p.recover.Clicked(gtx) {
		p.start(w, "recover")
	}
	for !p.busy && p.interrupt.Clicked(gtx) {
		if !p.armed {
			p.armed = true
		} else {
			p.start(w, "crash")
		}
	}
	for p.copy.Clicked(gtx) {
		gtx.Execute(clipboard.WriteCmd{Type: "text/plain", Data: io.NopCloser(strings.NewReader(p.report))})
		p.status = "Report copied."
	}
	var rows []layout.Widget
	label := func(t string, size unit.Sp) { rows = append(rows, material.Label(p.theme, size, t).Layout) }
	button := func(b *widget.Clickable, s string) {
		rows = append(rows, func(g layout.Context) layout.Dimensions {
			if p.busy {
				g = g.Disabled()
			}
			return material.Button(p.theme, b, s).Layout(g)
		})
	}
	label("Storage Probe", 30)
	label("Two mock peers share a test folder on this phone. Each run creates fresh sample data.", 15)
	base, _ := p.base()
	label(base, 13)
	label("Storage access", 20)
	label("Tap Set up storage access. On GrapheneOS, choose Set up Storage Scopes if offered, then add Documents/MuhDisk-Storage-Probe. If scopes are already enabled, long-press the app icon → App info → Storage Scopes to edit folders.", 14)
	button(&p.scope, "Set up storage access")
	label("Manual route: Settings → Apps → Special app access → All files access → Storage Probe. Allowing all files grants broader access. After a reinstall, return and tap Verify / recover last run.", 14)
	button(&p.run, "Run storage tests")
	button(&p.recover, "Verify / recover last run")
	if p.status != "" {
		label(p.status, 15)
	}
	if p.report != "" {
		for _, line := range strings.Split(p.report, "\n") {
			label(line, 14)
		}
		button(&p.copy, "Copy report")
	}
	button(&p.location, "Change test location")
	if p.editing {
		label("Parent folder inside internal storage", 14)
		rows = append(rows, func(g layout.Context) layout.Dimensions {
			if p.busy {
				g = g.Disabled()
			}
			return material.Editor(p.theme, &p.parent, "Documents").Layout(g)
		})
	}
	label("Recovery", 20)
	label("Interrupt a new run to close this app mid-update. Reopen it and tap Verify / recover last run. For a reinstall test, reinstall this APK, regrant the folder and tap Verify again.", 14)
	if p.armed {
		button(&p.interrupt, "Confirm: close app at checkpoint")
	} else {
		button(&p.interrupt, "Test an interrupted write")
	}
	layout.UniformInset(unit.Dp(16)).Layout(gtx, func(g layout.Context) layout.Dimensions {
		return material.List(p.theme, &p.scroll).Layout(g, len(rows), func(g layout.Context, i int) layout.Dimensions {
			return layout.Inset{Bottom: unit.Dp(9)}.Layout(g, rows[i])
		})
	})
}
