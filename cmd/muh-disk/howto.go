//go:build linux && !android

package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/UberDever/muh-disk/docs"
)

const howtoHelp = `muh-disk howto [NUMBER | GUIDE | SEARCH WORDS]

  muh-disk howto                 List all guides
  muh-disk howto 1               Open the first guide
  muh-disk howto send-changes    Open a guide by name
  muh-disk howto sync            Find topics containing “sync”
`

func guideName(target string) string {
	name := strings.TrimPrefix(target, "how-to/")
	return strings.Replace(name, ".md", "", 1)
}

func howto(args []string) (string, error) {
	query := strings.ToLower(strings.TrimSpace(strings.Join(args, " ")))
	switch query {
	case "help", "--help", "-h":
		return howtoHelp, nil
	case "list":
		query = ""
	}
	index, err := docs.Read(docs.Index)
	if err != nil {
		return "", err
	}
	var matches []string
	var out strings.Builder
	var group, printed string
	number := 0
	for _, b := range index.Blocks {
		if b.Level == 2 {
			group = b.Text()
			continue
		}
		for _, s := range b.Spans {
			if s.Target == "" {
				continue
			}
			number++
			name := guideName(s.Target)
			if query == strconv.Itoa(number) || query == name || query == strings.TrimPrefix(s.Target, "how-to/") {
				return printGuide(s.Target)
			}
			search := strings.ToLower(s.Text + " " + strings.ReplaceAll(name, "-", " "))
			if !strings.Contains(search, query) {
				continue
			}
			matches = append(matches, s.Target)
			if group != printed {
				fmt.Fprintf(&out, "\n%s\n", group)
				printed = group
			}
			fmt.Fprintf(&out, "  %2d  %s\n", number, s.Text)
		}
	}
	// Links to particular sections and technical references need not have
	// their own entry in the how-to index.
	if query != "" {
		name, anchor, hasAnchor := strings.Cut(query, "#")
		name = strings.TrimSuffix(name, ".md")
		if hasAnchor || name == "cli" || name == "build" || strings.HasPrefix(name, "replica-design/") {
			if !strings.Contains(name, "/") && name != "cli" && name != "build" {
				name = "how-to/" + name
			}
			ref := name + ".md"
			if hasAnchor {
				ref += "#" + anchor
			}
			return printGuide(ref)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no guide matches %q. Run muh-disk howto for the list", query)
	case 1:
		return printGuide(matches[0])
	}
	return "Open a topic with muh-disk howto 1. Search with muh-disk howto sync.\n" + out.String(), nil
}

func printGuide(target string) (string, error) {
	p, err := docs.Read(target)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	var links []string
	for i, b := range p.Blocks[p.Start:] {
		if p.Start > 0 && i > 0 && b.Level != 0 && b.Level <= p.Blocks[p.Start].Level {
			break
		}
		if i > 0 {
			out.WriteString("\n\n")
		}
		for j, s := range b.Spans {
			out.WriteString(s.Text)
			if s.Target == "" || j+1 < len(b.Spans) && b.Spans[j+1].Target == s.Target {
				continue
			}
			n := slices.Index(links, s.Target)
			if n < 0 {
				n = len(links)
				links = append(links, s.Target)
			}
			fmt.Fprintf(&out, " [%d]", n+1)
		}
	}
	out.WriteByte('\n')
	if len(links) > 0 {
		out.WriteByte('\n')
		for i, ref := range links {
			if !strings.HasPrefix(ref, "https://") {
				ref = "muh-disk howto " + guideName(ref)
			}
			fmt.Fprintf(&out, "[%d] %s\n", i+1, ref)
		}
	}
	return out.String(), nil
}
