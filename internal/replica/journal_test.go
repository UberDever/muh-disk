package replica

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecentEventsKeepOutcomesAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	j := new(Journal)
	must(t, j.StartDisk(dir))
	j.Add("photos", "done", "Committed 2 paths · abcd1234") // 0.3.9 history
	j.Add("photos", "done", "Repository open")
	j.Add("photos", "waiting", "Connect both devices to the same Wi-Fi")
	j.Add("photos", "info", "Loaded peer ID abcd")
	j.Add("photos", "result", "Paired tablet")
	j.Add("photos", "warning", "Kept a changed local file")
	j.Add("notes", "result", "Another repository")
	err := &url.Error{Op: "Get", URL: "https://192.0.2.1:8080/v3/head", Err: fmt.Errorf("dial on Wi-Fi: %w", os.ErrDeadlineExceeded)}
	j.AddError("photos", err)
	for range 250 {
		j.Add("photos", "detail", "Received an IPFS block")
	}
	check := func() {
		t.Helper()
		recent := j.RecentEvents("photos")
		if len(recent) != 4 || recent[0].Summary != "Connection to 192.0.2.1:8080 timed out" ||
			recent[1].Level != "warning" || recent[2].Message != "Paired tablet" || recent[3].Message != "Committed 2 paths · abcd1234" {
			t.Fatalf("unexpected recent events: %+v", recent)
		}
		all := j.Events("photos", 251)
		if len(all) != 251 || all[250].Message != err.Error() || j.Events("photos", 1)[0].Level != "detail" {
			t.Fatal("full log lost the connection error or block details")
		}
	}
	check()
	must(t, j.CloseDisk())
	j = new(Journal)
	must(t, j.StartDisk(dir))
	defer j.CloseDisk()
	must(t, j.RestoreHistory("photos"))
	check()
}

func TestLogExportSurvivesRestartAndRotates(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	j := new(Journal)
	must(t, j.StartDisk(dir))
	j.Add("photos", "info", "first retired record")
	padding := strings.Repeat("x", 7000)
	for n := 0; n < 800; n++ {
		j.Add("photos", "detail", padding)
	}
	j.Add("photos", "error", "tablet lost the response")
	must(t, j.CloseDisk())
	j = new(Journal)
	must(t, j.StartDisk(dir))
	defer j.CloseDisk()
	j.Add("photos", "done", "manual sync complete")
	var out bytes.Buffer
	must(t, j.ExportLogs(&out, "photos"))
	z, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	must(t, err)
	if len(z.File) != 4 {
		t.Fatalf("expected 4 retained log segments, got %d", len(z.File))
	}
	var all bytes.Buffer
	for _, f := range z.File {
		r, e := f.Open()
		must(t, e)
		_, e = io.Copy(&all, r)
		must(t, e)
		must(t, r.Close())
	}
	contents := all.String()
	if strings.Contains(contents, "first retired record") || !strings.Contains(contents, "tablet lost the response") || !strings.Contains(contents, "manual sync complete") {
		t.Fatal("archive did not retain the expected sessions")
	}
}

func TestExportPairedDiagnosticsAfterRotation(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	must(t, a.Peer(peerFor(b), false))
	must(t, b.Peer(peerFor(a), false))
	secret := "unique note payload for export check"
	putFile(t, a, "sample.txt", secret)
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{peerFor(b)}))
	waitComplete(t, b)
	head, _ := a.Heads()
	b.Close()
	for _, r := range []*Repo{a, b} {
		journal := new(Journal)
		must(t, journal.StartDisk(t.TempDir()))
		journal.Add(r.Root, "info", "prior event")
		for range 500 {
			journal.Add(r.Root, "detail", strings.Repeat("x", 7000))
		}
		journal.Add(r.Root, "result", "last event")
		diagnostic := Diagnostics(r.Root, r.Config(), r)
		peer := a
		if r == a {
			peer = b
		}
		addr := diagnostic["listenerAddress"]
		if (addr == "Unavailable") != (r == b) || diagnostic["head"] != head || diagnostic["oldHead"] != head || diagnostic["fingerprint"] != r.ID || diagnostic["peers"].([]Peer)[0].ID != peer.ID {
			t.Fatal(diagnostic)
		}
		data, err := json.Marshal(diagnostic)
		must(t, err)
		var buf bytes.Buffer
		must(t, journal.ExportLogs(&buf, r.Root, data))
		must(t, journal.CloseDisk())
		archive, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		must(t, err)
		if len(archive.File) < 3 {
			t.Fatal("missing rotation")
		}
		var found bool
		for _, f := range archive.File {
			rd, err := f.Open()
			must(t, err)
			v, err := io.ReadAll(rd)
			must(t, err)
			must(t, rd.Close())
			if f.Name == "diagnostics.json" {
				found = bytes.Equal(data, v)
			}
			if bytes.Contains(v, []byte(secret)) || bytes.Contains(v, []byte("PRIVATE KEY")) || bytes.Contains(v, []byte("IdentityPEM")) {
				t.Fatal("secret in export")
			}
		}
		if !found {
			t.Fatal("missing diagnostic snapshot")
		}
	}
}

func TestIndependentLogRetention(t *testing.T) {
	dir := t.TempDir()
	const quiet, busy = "one/photos", "two/photos"
	j := new(Journal)
	j.Add("", "warning", "app")
	j.Add(quiet, "result", "retained")
	must(t, j.StartDisk(dir))
	for i := range fullLimit + 100 {
		j.Add(busy, "result", fmt.Sprintf("%d-%s", i, strings.Repeat("x", 2300)))
	}
	check := func(j *Journal) {
		t.Helper()
		for repo, want := range map[string]string{"": "app", quiet: "retained"} {
			for _, events := range [][]Event{j.RecentEvents(repo), j.Events(repo, fullLimit)} {
				if len(events) != 1 || events[0].Repo != repo || events[0].Message != want {
					t.Fatalf("lost or mixed events for %q", repo)
				}
			}
			var buf bytes.Buffer
			must(t, j.ExportLogs(&buf, repo))
			z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
			must(t, err)
			if len(z.File) != 1 {
				t.Fatalf("unexpected rotation for %q", repo)
			}
			b, err := fs.ReadFile(z, "current.log")
			must(t, err)
			var e Event
			must(t, json.Unmarshal(b, &e))
			if e.Repo != repo || e.Message != want {
				t.Fatal("unrelated log event")
			}
		}
	}
	check(j)
	if len(j.Events(busy, 10000)) != fullLimit || len(j.RecentEvents(busy)) != recentLimit {
		t.Fatal("unbounded memory history")
	}
	must(t, j.CloseDisk())
	j = new(Journal)
	must(t, j.StartDisk(dir))
	defer j.CloseDisk()
	must(t, j.RestoreHistory(""))
	if len(j.Events(quiet, 1)) != 0 {
		t.Fatal("app restored an unrelated repository")
	}
	must(t, j.RestoreHistory(quiet))
	check(j)
}

func TestSplitLegacyLogsOnce(t *testing.T) {
	dir := t.TempDir()
	const root = "../photos"
	write := func(name string, events ...Event) {
		var buf bytes.Buffer
		for _, e := range events {
			must(t, json.NewEncoder(&buf).Encode(e))
		}
		must(t, os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0600))
	}
	write("previous-1.log", Event{Repo: root, Level: "result", Message: "old"}, Event{Repo: "other", Message: "unrelated"})
	write("current.log", Event{Message: "device"}, Event{Repo: root, Level: "result", Message: "new"})
	j := new(Journal)
	must(t, j.StartDisk(dir))
	j.Add(root, "result", "background")
	must(t, j.CloseDisk())
	for _, name := range []string{"previous-1.log", "current.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("mixed log %s remains", name)
		}
	}
	j = new(Journal)
	must(t, j.StartDisk(dir))
	defer j.CloseDisk()
	j.Add(root, "result", "foreground")
	for range 2 {
		must(t, j.RestoreHistory(root))
	}
	got := j.RecentEvents(root)
	if len(got) != 4 || got[0].Message != "foreground" || got[1].Message != "background" || got[2].Message != "new" || got[3].Message != "old" {
		t.Fatal(got)
	}
	must(t, j.RestoreHistory(""))
	if app := j.Events("", 10); len(app) != 1 || app[0].Message != "device" {
		t.Fatal(app)
	}
}
