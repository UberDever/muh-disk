//go:build android

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/font/opentype"
	"gioui.org/layout"
	"gioui.org/text"
	"gioui.org/x/explorer"
)

// Android vendors can install Segoe UI as a system family. Stock Android
// users can import their licensed font into private app storage.
const uiTypeface font.Typeface = "Segoe UI, Roboto, Go"

func firstFrameShaper() *text.Shaper {
	return text.NewShaper(text.NoSystemFonts(), text.WithCollection(gofont.Regular()))
}

// Keep the original filename so existing imports survive upgrades.
const importedFont = "SegoeUI.font"

func parseFont(data []byte) ([]font.FontFace, error) {
	faces, err := opentype.ParseCollection(data)
	if err != nil {
		return nil, err
	}
	if len(faces) == 0 || strings.TrimSpace(string(faces[0].Font.Typeface)) == "" {
		return nil, errors.New("Choose a font with a family name")
	}
	return faces, nil
}

func appFont(faces []font.FontFace) (*text.Shaper, font.Typeface) {
	family := uiTypeface
	if len(faces) > 0 {
		family = faces[0].Font.Typeface + ", " + uiTypeface
	}
	return text.NewShaper(text.WithCollection(append(faces, gofont.Regular()...))), family
}

func (p *panel) loadAppearance() {
	var faces []font.FontFace
	columns := 2
	dir, err := app.DataDir()
	if err == nil {
		if data, err := os.ReadFile(filepath.Join(dir, "tile-columns")); err == nil {
			if n, err := strconv.Atoi(string(data)); err == nil && n >= 1 {
				columns = n
			}
		}
		if data, err := os.ReadFile(filepath.Join(dir, importedFont)); err == nil {
			faces, err = parseFont(data)
			if err != nil {
				p.journal.Add("", "error", "Read imported font: "+err.Error())
			}
		}
	}
	shaper, family := appFont(faces)
	p.completed <- func() { p.columns, p.th.Shaper, p.th.Face = columns, shaper, family }
	p.win.Invalidate()
}

func saveAppearance(name string, data []byte) error {
	dir, err := app.DataDir()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, name+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

func (p *panel) appearanceRows() {
	p.label(fmt.Sprintf("Grid columns · %d", p.columns))
	p.rows = append(p.rows, func(g G) D {
		change := func(delta int) {
			n := p.columns + delta
			if n < 1 {
				return
			}
			if err := saveAppearance("tile-columns", []byte(strconv.Itoa(n))); err != nil {
				p.log("error", err.Error())
				return
			}
			p.columns = n
		}
		return layout.Flex{}.Layout(g,
			layout.Flexed(1, func(g G) D {
				if p.columns <= 1 {
					g = g.Disabled()
				}
				return p.button(g, "fewer-columns", "Fewer", func() { change(-1) })
			}),
			layout.Rigid(layout.Spacer{Width: 6}.Layout),
			layout.Flexed(1, func(g G) D {
				if p.columns >= p.gridLimit {
					g = g.Disabled()
				}
				return p.button(g, "more-columns", "More", func() { change(1) })
			}),
		)
	})
	p.addButton("import-font", "Import font", p.importFont)
	p.label("We advise to use Segoe UI.")
}

func (p *panel) importFont() {
	p.action(func() error {
		// Android document providers can report font files as generic binary data.
		// Validate the selected file by its OpenType metadata below.
		f, err := p.picker.ChooseFile()
		if errors.Is(err, explorer.ErrUserDecline) {
			return nil
		}
		if err != nil {
			return err
		}
		defer f.Close()
		const limit = 32 << 20
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil {
			return err
		}
		if len(data) > limit {
			return errors.New("Font exceeds 32 MiB")
		}
		faces, err := parseFont(data)
		if err != nil {
			return err
		}
		if err := saveAppearance(importedFont, data); err != nil {
			return err
		}
		shaper, family := appFont(faces)
		p.completed <- func() {
			p.th.Shaper, p.th.Face = shaper, family
			p.log("result", "Using "+string(faces[0].Font.Typeface))
		}
		return nil
	})
}
