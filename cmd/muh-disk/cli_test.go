//go:build linux && !android

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/internal/replica"
)

func TestGroupedCLI(t *testing.T) {
	for in, want := range map[string]string{
		"version": "version", "--version": "version", "-version": "version",
		"peer offers": "offers", "peer pair phone abc": "pair", "repo list": "repos",
		"repo accept phone personal": "accept", "--repo /tmp/x repo sync phone": "sync",
		"transfer cancel --all": "transfer-cancel", "transfer retry photo.jpg": "transfer-retry",
		"transfer list": "transfer-list", "settings show": "settings-show", "log show --device": "log-show",
	} {
		got, err := parseCLI(strings.Fields(in))
		if err != nil || got.cmd != want {
			t.Errorf("%s: %#v %v", in, got, err)
		}
	}
	for _, in := range []string{"-version version", "version version", "--version --version", "--version repo init", "-v version", "sync", "devices", "accept a b", "offers", "pair a b", "init", "stage", "repo invalid", "repo accept phone", "peer pair phone", "repo commit extra", "repo sync --mime a", "repo resolve phone bad", "transfer cancel", "transfer retry --all photo.jpg", "repo stage --all", "log show --device --repo foo", "repo list --device"} {
		if _, err := parseCLI(strings.Fields(in)); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
	for _, group := range []string{"repo", "peer", "settings", "log", "transfer"} {
		a, err := parseCLI([]string{group, "--help"})
		b, e := parseCLI([]string{"help", group})
		if err != nil || e != nil || a.output != b.output || !strings.Contains(a.output, group+" ACTION") {
			t.Fatal(group, err, e)
		}
	}
	for _, args := range [][]string{{"-v", "repo", "sync"}, {"log", "show", "-v"}} {
		o, err := parseCLI(args)
		if err != nil || !o.verbose {
			t.Fatal(o, err)
		}
	}
}

func TestOfferNames(t *testing.T) {
	offers := []replica.Offer{{Name: "photos", ID: "one"}, {Name: "photos", ID: "two"}, {Name: "notes", ID: "three"}}
	for _, name := range []string{"photos", "missing"} {
		if _, err := offeredRepo(offers, name); err == nil {
			t.Fatal(name)
		}
	}
	for name, want := range map[string]string{"two": "two", "notes": "three"} {
		if o, err := offeredRepo(offers, name); err != nil || o.ID != want {
			t.Fatal(name, o, err)
		}
	}
}

func TestBriefAndVerbose(t *testing.T) {
	var j replica.Journal
	var brief, full bytes.Buffer
	j.Output = func(e replica.Event) { printEvent(&brief, e, false); printEvent(&full, e, true) }
	j.Add("", "detail", "block detail")
	j.Add("", "info", "Serving Git HEAD abc")
	j.Add("", "result", "checkout complete")
	printEvent(&brief, replica.Event{Level: "error", Summary: "short error", Message: "full error"}, false)
	if len(j.RecentEvents("")) != 2 || strings.Contains(brief.String(), "block detail") || !strings.Contains(full.String(), "block detail") || !strings.Contains(brief.String(), "Serving Git HEAD") || !strings.Contains(brief.String(), "short error") || strings.Contains(brief.String(), "full error") {
		t.Fatal(brief.String(), full.String())
	}
}

func TestTransferSocket(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("x", 115))
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	stop, err := serveTransfers(dir, map[string]*replica.Repo{"repo": {}})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	st, err := os.Stat(filepath.Join(dir, "transfer.sock"))
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, err)
	}
	for _, test := range []struct {
		q  transferRequest
		ok bool
	}{
		{transferRequest{Folder: "repo", Command: "transfer-list"}, true},
		{transferRequest{Folder: "elsewhere", Command: "transfer-list"}, false},
		{transferRequest{Folder: "repo", Command: "transfer-retry", Paths: []string{"missing"}}, false},
		{transferRequest{Folder: "repo", Command: "remove"}, false},
	} {
		if _, err := requestTransfers(t.Context(), dir, test.q); (err == nil) != test.ok {
			t.Fatal(test.q, err)
		}
	}
}

func TestSyncPeersDistinguishesPairingAndSharing(t *testing.T) {
	phone := replica.Peer{Name: "phone", ID: "abc"}
	tablet := replica.Peer{Name: "tablet", ID: "def"}
	paired := []replica.Peer{phone, tablet}
	for _, tc := range []struct {
		ref, want string
	}{
		{"phone", "muh-disk repo share phone"},
		{"abc", "muh-disk repo share abc"},
		{"missing", "unknown device"},
	} {
		got, err := syncPeers([]replica.Peer{tablet}, paired, []string{"tablet", tc.ref})
		if got != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatal(got, err)
		}
	}
	got, err := syncPeers(paired, paired, []string{"phone", "abc"})
	if err != nil || len(got) != 1 || got[0] != phone {
		t.Fatal(got, err)
	}
}

func TestRepoDeinitFolder(t *testing.T) {
	for in, want := range map[string]string{
		"repo deinit":             ".",
		"repo deinit /old":        "/old",
		"--repo /old repo deinit": "/old",
		"repo deinit --repo /old": "/old",
	} {
		got, err := parseCLI(strings.Fields(in))
		if err != nil || got.cmd != "deinit" || got.folder != want {
			t.Errorf("%s: %#v %v", in, got, err)
		}
	}
	for _, args := range [][]string{
		{"repo", "deinit", "one", "two"},
		{"--repo", "one", "repo", "deinit", "two"},
		{"repo", "deinit", ""},
		{"repo", "deinit", "--repo", ""},
	} {
		if _, err := parseCLI(args); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}
