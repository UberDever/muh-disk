//go:build linux && !android

package main

import (
	"strings"
	"testing"
)

func TestHowto(t *testing.T) {
	for input, want := range map[string]string{
		"help":                     "howto",
		"help howto":               "muh-disk howto 1",
		"howto --help":             "send-changes",
		"howto":                    "Copy a folder from my PC",
		"howto list":               "Fix a problem",
		"howto 1":                  "muh-disk howto automatic-sync",
		"howto send-changes":       "muh-disk repo stage",
		"howto send-changes.md":    "muh-disk repo stage",
		"howto add another device": "Add another device\n",
		"howto sync":               "My devices missed a scheduled sync",
		"howto cli#serve-in-the-background-with-systemd": "ExecStart=",
		"howto send-changes#sync-only":                   "To get updates",
	} {
		opt, err := parseCLI(strings.Fields(input))
		if err != nil || opt.cmd != "" || !strings.Contains(opt.output, want) {
			t.Errorf("%s: %v, output %.140q does not contain %q", input, err, opt.output, want)
		}
	}
	for _, input := range []string{"howto 999", "howto nonsense", "howto ../../../etc/passwd", "howto --wrong", "--repo file howto", "howto send-changes#missing"} {
		if _, err := parseCLI(strings.Fields(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func TestHowtoSection(t *testing.T) {
	opt, err := parseCLI([]string{"howto", "11"})
	if err != nil || !strings.HasPrefix(opt.output, "Keep your PC available\n") || strings.Contains(opt.output, "Device in use") || !strings.Contains(opt.output, "muh-disk howto cli#serve-in-the-background-with-systemd") {
		t.Errorf("section: %v, %s", err, opt.output)
	}
}
