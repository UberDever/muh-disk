package main

import (
	"io"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/io/clipboard"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gioui.org/x/richtext"

	"github.com/UberDever/muh-disk/docs"
)

const guidesTitle = "How-to guides"

type guideVisit struct {
	target   string
	position layout.Position
}

type guideRow struct {
	tap  widget.Clickable
	text richtext.InteractiveText
}

type guideReader struct {
	target      string
	history     []guideVisit
	page        docs.Page
	list        widget.List
	rows        []guideRow
	copiedUntil time.Time
	copied      string
}

func (r *guideReader) show(target string) {
	page, err := docs.Read(target)
	if err != nil {
		page = docs.Page{Blocks: []docs.Block{{Spans: []docs.Span{{Text: err.Error()}}}}}
	}
	r.target, r.page = target, page
	r.rows = make([]guideRow, len(page.Blocks))
	r.list = widget.List{}
	r.list.Axis = layout.Vertical
	r.list.ScrollTo(page.Start)
}

func (r *guideReader) follow(target string) {
	r.history = append(r.history, guideVisit{r.target, r.list.Position})
	r.show(target)
}

func (r *guideReader) back() bool {
	i := len(r.history) - 1
	if i < 0 {
		return false
	}
	visit := r.history[i]
	r.history = r.history[:i]
	r.show(visit.target)
	r.list.Position = visit.position
	return true
}

func (r *guideReader) copyText(g G, value string) {
	g.Execute(clipboard.WriteCmd{Type: "text/plain", Data: io.NopCloser(strings.NewReader(value))})
	r.copied, r.copiedUntil = value, g.Now.Add(2*time.Second)
	g.Execute(op.InvalidateCmd{})
}

func (r *guideReader) layout(g G, th *material.Theme, openURL func(string) error) D {
	if r.target == "" {
		r.show(docs.Index)
	}
	// Change the page only after the list finishes measuring the current rows.
	var next string
	d := material.List(th, &r.list).Layout(g, len(r.rows), func(g G, i int) D {
		b, row := r.page.Blocks[i], &r.rows[i]
		if b.Level != 0 {
			if r.target == docs.Index && b.Level == 1 {
				return D{}
			}
			title := material.H6(th, b.Text())
			title.Font.Weight = font.Medium
			title.Color = th.ContrastBg
			if b.Level == 1 {
				title = material.H5(th, b.Text())
			}
			return layout.Inset{Top: 14, Bottom: 6}.Layout(g, title.Layout)
		}
		if r.target == docs.Index && len(b.Spans) == 1 && b.Spans[0].Target != "" {
			if row.tap.Clicked(g) {
				next = b.Spans[0].Target
			}
			return guideButton(g, th, &row.tap, b.Text(), func(g G) D {
				return material.Body1(th, b.Text()).Layout(g)
			})
		}
		if b.Fenced {
			value := b.Text()
			if row.tap.Clicked(g) {
				r.copyText(g, value)
			}
			return guideButton(g, th, &row.tap, "Copy text", func(g G) D {
				action := "Copy"
				if r.copied == value && g.Now.Before(r.copiedUntil) {
					action = "Copied"
					g.Execute(op.InvalidateCmd{At: r.copiedUntil})
				}
				label := material.Body2(th, value)
				label.Font.Typeface = "Go Mono"
				copyLabel := material.Body2(th, action)
				copyLabel.Color = th.ContrastBg
				return layout.Flex{Axis: layout.Vertical, Gap: g.Dp(8)}.Layout(g,
					layout.Rigid(label.Layout), layout.Rigid(copyLabel.Layout))
			})
		}
		for {
			span, event, ok := row.text.Update(g)
			if !ok {
				break
			}
			if event.Type == richtext.Click || event.Type == richtext.LongPress {
				link, _ := span.Get("link").(string)
				value, _ := span.Content()
				switch {
				case link == "":
					r.copyText(g, value)
				case strings.HasPrefix(link, "https://"):
					if event.Type == richtext.LongPress || openURL(link) != nil {
						r.copyText(g, link)
					}
				default:
					next = link
				}
			}
		}
		spans := make([]richtext.SpanStyle, len(b.Spans))
		for j, s := range b.Spans {
			style := richtext.SpanStyle{Content: s.Text, Size: th.TextSize, Font: font.Font{Typeface: th.Face}, Color: th.Fg}
			if s.Bold {
				style.Font.Weight = font.Bold
			}
			if s.Code {
				style.Font.Typeface = "Go Mono"
				style.Size *= 0.9
				style.Color = rgb(0x9de8d0)
				style.Interactive = true
			}
			if s.Target != "" {
				style.Interactive = true
				style.Set("link", s.Target)
				style.Color = th.ContrastBg
				style.Font.Weight = font.Medium
			}
			spans[j] = style
		}
		body := richtext.Text(&row.text, th.Shaper, spans...)
		return layout.Inset{Top: 6, Bottom: 6}.Layout(g, body.Layout)
	})
	if next != "" {
		r.follow(next)
		g.Execute(op.InvalidateCmd{})
	}
	return d
}

func guideButton(g G, th *material.Theme, tap *widget.Clickable, label string, content layout.Widget) D {
	return layout.Inset{Top: 3, Bottom: 3}.Layout(g, func(g G) D {
		style := material.ButtonLayout(th, tap)
		style.CornerRadius = 0
		style.Background = rgb(0x25363f)
		g.Constraints.Min.Y = g.Dp(48)
		return style.Layout(g, func(g G) D {
			semantic.DescriptionOp(label).Add(g.Ops)
			return layout.UniformInset(12).Layout(g, content)
		})
	})
}
