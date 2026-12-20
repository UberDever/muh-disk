// Package docs reads the published Markdown directly from both executables.
package docs

import (
	"embed"
	"fmt"
	"path"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	table "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

//go:embed how-to/*.md cli.md build.md replica-design/*.md
var files embed.FS

const Index = "how-to/README.md"

// A target is a path inside files, optionally followed by a heading fragment.
// Links outside the bundled documentation are absolute HTTPS URLs.
type Span struct {
	Text, Target string
	Bold, Code   bool
}

type Block struct {
	Level  int // 1–6 for headings, zero for body text
	Spans  []Span
	Fenced bool
}

func (b Block) Text() string {
	var s strings.Builder
	for _, span := range b.Spans {
		s.WriteString(span.Text)
	}
	return s.String()
}

type Page struct {
	Blocks []Block
	Start  int // block containing the requested heading
}

// Read parses only the requested document. A scheduled sync never loads the reader.
func Read(target string) (Page, error) {
	file, fragment, _ := strings.Cut(target, "#")
	data, err := files.ReadFile(file)
	if err != nil {
		return Page{}, fmt.Errorf("unknown guide %q", file)
	}
	tree := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(text.NewReader(data))
	r := reader{source: data, file: file}
	r.blocks(tree)
	if fragment != "" {
		for i, b := range r.Blocks {
			if b.Level > 0 && anchor(b.Text()) == fragment {
				r.Start = i
				return r.Page, nil
			}
		}
		return Page{}, fmt.Errorf("unknown section %q in %s", fragment, file)
	}
	return r.Page, nil
}

func anchor(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case unicode.IsLetter(r), unicode.IsNumber(r), r == '-', r == '_':
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

type reader struct {
	Page
	source []byte
	file   string
}

func (r *reader) link(href string) string {
	if strings.HasPrefix(href, "https://") {
		return href
	}
	name, fragment, _ := strings.Cut(href, "#")
	if name == "" {
		name = r.file
	} else {
		name = path.Join(path.Dir(r.file), name)
	}
	if !strings.HasSuffix(name, ".md") {
		return "https://github.com/UberDever/muh-disk/blob/master/" + path.Join("docs", name)
	}
	if fragment != "" {
		name += "#" + fragment
	}
	return name
}

func (r *reader) inline(n ast.Node, style Span) (out []Span) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		s := style
		switch v := c.(type) {
		case *ast.Link:
			s.Target = r.link(string(v.Destination))
		case *ast.CodeSpan:
			s.Code = true
		case *ast.Emphasis:
			s.Bold = true
		case *ast.Text:
			s.Text = string(v.Value(r.source))
			if v.SoftLineBreak() || v.HardLineBreak() {
				s.Text += " "
			}
		case *ast.String:
			s.Text = string(v.Value)
		}
		if s.Text != "" {
			out = append(out, s)
		} else if c.HasChildren() {
			out = append(out, r.inline(c, s)...)
		}
	}
	return out
}

func (r *reader) blocks(parent ast.Node) {
	list, _ := parent.(*ast.List)
	number := 0
	if list != nil {
		number = list.Start
	}
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		var b Block
		switch v := n.(type) {
		case *ast.Heading:
			b.Level = v.Level
			b.Spans = r.inline(n, Span{})
		case *ast.Paragraph, *ast.TextBlock:
			b.Spans = r.inline(n, Span{})
		case *ast.ListItem:
			first := len(r.Blocks)
			r.blocks(n)
			if first < len(r.Blocks) && r.file != Index {
				prefix := "• "
				if list.IsOrdered() {
					prefix = fmt.Sprintf("%d. ", number)
					number++
				}
				row := &r.Blocks[first]
				row.Spans = append([]Span{{Text: prefix, Bold: true}}, row.Spans...)
			}
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			b.Fenced = true
			b.Spans = []Span{{Text: strings.TrimSuffix(string(n.Lines().Value(r.source)), "\n"), Code: true}}
		case *table.Table:
			r.table(n)
		case *ast.HTMLBlock:
			// Expand GitHub's collapsible note-recovery example for offline readers.
			_, rest, ok := strings.Cut(string(v.Lines().Value(r.source)), "<summary>")
			if ok {
				title, _, _ := strings.Cut(rest, "</summary>")
				b.Level = 3
				b.Spans = []Span{{Text: title}}
			}
		default:
			r.blocks(n)
		}
		if len(b.Spans) > 0 {
			r.Blocks = append(r.Blocks, b)
		}
	}
}

// Stack cells under the first column so even wide tables fit on a phone.
func (r *reader) table(n ast.Node) {
	header := n.FirstChild()
	for row := header.NextSibling(); row != nil; row = row.NextSibling() {
		var b Block
		h := header.FirstChild()
		for c := row.FirstChild(); c != nil; c = c.NextSibling() {
			first := c == row.FirstChild()
			if !first {
				label := " — "
				if row.ChildCount() > 2 {
					label = "\n" + string(h.Lines().Value(r.source)) + " · "
				}
				b.Spans = append(b.Spans, Span{Text: label})
			}
			b.Spans = append(b.Spans, r.inline(c, Span{Bold: first})...)
			h = h.NextSibling()
		}
		r.Blocks = append(r.Blocks, b)
	}
}
