package replica

import (
	"archive/zip"
	"bytes"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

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
	must(t, j.ExportLogs(&out))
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
