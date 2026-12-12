package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

func TestLogExportScope(t *testing.T) {
	dir := t.TempDir()
	j := new(replica.Journal)
	if err := j.StartDisk(filepath.Join(dir, "logs")); err != nil {
		t.Fatal(err)
	}
	c := &mobileCatalog{journal: j}
	defer c.close(j)
	r, err := c.attach(filepath.Join(dir, "repositories"), "", filepath.Join(t.TempDir(), "photos"), j, replica.DefaultMIMERules)
	if err != nil {
		t.Fatal(err)
	}
	j.Add("", "info", "system message")
	j.Add("another", "warning", "unrelated message")
	j.Add(r.Root, "result", "repository message")
	for _, current := range []*replica.Repo{nil, r} {
		var buf bytes.Buffer
		if err := exportJournal(&buf, j, current, "test", map[string]any{"api": 37}); err != nil {
			t.Fatal(err)
		}
		z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Fatal(err)
		}
		data, err := fs.ReadFile(z, "diagnostics.json")
		if err != nil {
			t.Fatal(err)
		}
		var info struct{ Repositories []map[string]any }
		if err := json.Unmarshal(data, &info); err != nil {
			t.Fatal(err)
		}
		logs, err := fs.ReadFile(z, "current.log")
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(logs, []byte("unrelated message")) || bytes.Contains(logs, []byte("system message")) != (current == nil) || bytes.Contains(logs, []byte("repository message")) != (current != nil) {
			t.Fatal("export included the wrong log")
		}
		name := archiveName(current, time.Now())
		if current == nil {
			if len(info.Repositories) != 0 || bytes.Contains(data, []byte(r.Folder)) || strings.Contains(name, "photos") {
				t.Fatal("app export contained repository details")
			}
		} else if len(info.Repositories) != 1 || info.Repositories[0]["fingerprint"] != r.ID || !strings.Contains(name, "photos") {
			t.Fatal("missing selected repository")
		}
	}
}
