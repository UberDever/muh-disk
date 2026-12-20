package docs

import (
	"io/fs"
	"strings"
	"testing"
)

func TestPublishedLinks(t *testing.T) {
	indexed := map[string]bool{}
	if err := fs.WalkDir(files, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		page, err := Read(file)
		if err != nil {
			return err
		}
		if len(page.Blocks) == 0 || page.Blocks[0].Level != 1 {
			t.Fatalf("%s has no title", file)
		}
		for _, b := range page.Blocks {
			for _, s := range b.Spans {
				if s.Target == "" || strings.HasPrefix(s.Target, "https://") {
					continue
				}
				dest, err := Read(s.Target)
				if err != nil {
					t.Errorf("%s: %v", file, err)
					continue
				}
				if strings.Contains(s.Target, "#") && dest.Start == 0 {
					t.Errorf("%s missed %s", file, s.Target)
				}
				if file == Index {
					if len(b.Spans) != 1 {
						t.Errorf("index entry must be a single link: %s", b.Text())
					}
					indexed[s.Target] = true
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	guides, err := fs.Glob(files, "how-to/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range guides {
		if file != Index && !indexed[file] {
			t.Errorf("%s is missing from the index", file)
		}
	}
}

func TestGuideContent(t *testing.T) {
	for target, want := range map[string]string{
		"how-to/files-on-multiple-devices.md":         "cd \"$HOME/Documents/Trip\" &&\nmuh-disk repo init &&",
		"how-to/automatic-sync.md":                    "Start UTC — 00:00",
		"how-to/organize-folders.md":                  "Where I want it · PC and phone",
		"how-to/recover-a-file.md":                    "Recover a small text note on Linux using Git",
		"how-to/move-folder.md":                       "4. Check the new path",
		"cli.md#serve-in-the-background-with-systemd": "ExecStart=%h/.local/bin/muh-disk",
	} {
		page, err := Read(target)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, b := range page.Blocks[page.Start:] {
			if strings.Contains(b.Text(), want) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: missing %q", target, want)
		}
	}
	for _, target := range []string{"../go.mod", "/etc/passwd", "how-to/update.md#missing"} {
		if _, err := Read(target); err == nil {
			t.Errorf("unexpectedly read %s", target)
		}
	}
}
