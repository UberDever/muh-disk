package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UberDever/muh-disk/internal/disk"
)

func commands(t *testing.T, prefix ...string) func(bool, ...string) string {
	return func(ok bool, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		command := append(prefix, args...)
		err := run(command, &out)
		if (err == nil) != ok {
			t.Fatalf("%v: %v", command, err)
		}
		return out.String()
	}
}

func TestSetupHelp(t *testing.T) {
	call := commands(t)
	for _, args := range [][]string{{"setup", "--help"}, {"help", "setup"}} {
		help := call(true, args...)
		for _, want := range []string{"[options] DIRECTORY", "setup .", "--stage=false", "outside DIRECTORY", "muh-disk peer"} {
			if !strings.Contains(help, want) {
				t.Errorf("%v help missing %q", args, want)
			}
		}
	}
}

func TestSetupStageAndDirectory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is required")
	}
	chdir := t.TempDir()
	t.Chdir(chdir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(chdir, "config"))
	t.Setenv("HOME", chdir)

	call := commands(t, "setup")
	call(false, "-git-dir", "metadata", "-stage", "false")
	for _, path := range []string{"false", "metadata"} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("setup should leave %s absent, got %v", path, err)
		}
	}

	call(true, "-git-dir", "metadata", "-stage", "false", "disk")
	call(true, "--device", "false", "disk")
	call(true, "--stage=false", "disk")
	repo, err := disk.Open("disk")
	if err != nil {
		t.Fatal(err)
	}
	if repo.Stage || repo.Device != "false" || filepath.Dir(repo.State) != filepath.Join(chdir, "metadata") {
		t.Fatalf("unexpected setup result: %+v", repo)
	}

	call(true, "--stage", "--", "false")
	repo, err = disk.Open("false")
	if err != nil || !repo.Stage {
		t.Fatalf("setup with an explicit false directory: repo=%+v err=%v", repo, err)
	}
}

func TestRepoCRUD(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	path := filepath.Join(base, "data")
	call := commands(t, "repo")
	call(false, "update", path)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("update created a worktree")
	}
	call(true, "create", "--device", "old", path)
	call(false, "create", path)
	call(true, "update", "--stage=false", path)
	info := call(true, "show", path)
	if !strings.Contains(info, "Device old") || !strings.Contains(info, "Stage copies false") {
		t.Fatal(info)
	}
	if !strings.Contains(call(true, "list"), path) {
		t.Fatal("missing repo")
	}
	call(true, "delete", path)
	if got := call(true, "list"); got != "" {
		t.Fatal(got)
	}
	call(false, "show", path)
	call(false, "update", path)
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		t.Fatal(err)
	}
	call(true, "create", path)
	if got := call(true, "show", path); !strings.Contains(got, "Stage copies false") {
		t.Fatal(got)
	}
	if err := os.Rename(path, path+"-moved"); err != nil {
		t.Fatal(err)
	}
	call(false, "update", path)
	call(true, "delete", path)
}

func TestResourceCommands(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	root := filepath.Join(base, "disk")
	target := filepath.Join(base, "peer folder")
	call := commands(t, "--repo", root)
	for _, resource := range []string{"repo", "peer", "device", "worker", "job"} {
		if call(true, resource, "--help") != call(true, "help", resource) {
			t.Fatal(resource)
		}
	}
	call(true, "repo", "create", root)
	call(true, "repo", "create", target)
	if call(true, "repos", "--porcelain") != call(true, "repo", "list", "--porcelain") {
		t.Fatal("repos alias")
	}
	call(true, "peer", "create", "phone", target)
	call(false, "peer", "create", "phone", target)
	call(false, "peer", "update", "missing", target)
	if call(true, "peer", "show", "phone") != call(true, "peer", "list") {
		t.Fatal("peer details")
	}
	call(true, "peer", "update", "phone", "mobile:/disk")
	if !strings.Contains(call(true, "peer", "show", "phone"), "mobile:/disk") {
		t.Fatal("update")
	}
	call(true, "peer", "phone", target)
	if err := os.WriteFile(filepath.Join(root, "p.png"), []byte("test image"), 0600); err != nil {
		t.Fatal(err)
	}
	call(true, "repo", "commit")
	jobs := call(true, "job", "list")
	fields := strings.Fields(jobs)
	if len(fields) == 0 {
		t.Fatal("missing job")
	}
	id := fields[0]
	if call(true, "job", "show", id) != jobs {
		t.Fatal("job details")
	}
	call(true, "job", "pause", id)
	call(true, "job", "resume", id)
	call(true, "worker", "once")
	if data, err := os.ReadFile(filepath.Join(target, "p.png")); err != nil || string(data) != "test image" {
		t.Fatal(err)
	}
	call(true, "peer", "delete", "phone")
	call(false, "peer", "show", target)
	call(false, "peer", "show", "phone")
	call(false, "peer", "delete", "phone")
	call(false, "job", "show", "../settings")
	if call(true, "peer", "list", "--porcelain") != "" {
		t.Fatal("peer remains")
	}
}
