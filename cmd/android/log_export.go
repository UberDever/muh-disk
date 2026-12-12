package main

import (
	"encoding/json"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/UberDever/muh-disk/internal/replica"
)

func archiveName(r *replica.Repo, now time.Time) string {
	prefix := "muh-disk-logs-"
	if r != nil {
		label := strings.Map(func(ch rune) rune {
			if unicode.IsLetter(ch) || unicode.IsDigit(ch) || ch == '-' {
				return ch
			}
			return '_'
		}, r.Config().Name)
		runes := []rune(label)
		prefix += string(runes[:min(36, len(runes))]) + "-"
	}
	return prefix + now.UTC().Format("20060102-150405") + ".zip"
}

// Capture the same replica for the ZIP contents and the diagnostic snapshot,
// even if the user switches repositories while Android shows the file picker.
func exportJournal(dst io.Writer, journal *replica.Journal, r *replica.Repo, version string, platform map[string]any) error {
	root := ""
	repos := []map[string]any{}
	if r != nil {
		root = r.Root
		repos = append(repos, replica.Diagnostics(root, r.Config(), r))
	}
	data, err := json.MarshalIndent(map[string]any{
		"capturedUTC": time.Now().UTC(), "appVersion": version,
		"platform": platform, "repositories": repos,
	}, "", "  ")
	if err != nil {
		return err
	}
	return journal.ExportLogs(dst, root, data)
}
