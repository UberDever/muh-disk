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

func TestSetupHelp(t *testing.T) {
	for _, args := range [][]string{{"setup", "--help"}, {"help", "setup"}} {
		var out bytes.Buffer
		if err := run(args, &out); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"[options] DIRECTORY", "setup .", "--stage=false", "outside DIRECTORY", "muh-disk peer"} {
			if !strings.Contains(out.String(), want) {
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

	var out bytes.Buffer
	if err := run([]string{"setup", "-git-dir", "metadata", "-stage", "false"}, &out); err == nil {
		t.Fatal("setup accepted a missing worktree directory")
	}
	for _, path := range []string{"false", "metadata"} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("setup should leave %s absent, got %v", path, err)
		}
	}

	if err := run([]string{"setup", "-git-dir", "metadata", "-stage", "false", "disk"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"setup", "--device", "false", "disk"}, {"setup", "--stage=false", "disk"}} {
		if err := run(args, &out); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := disk.Open("disk")
	if err != nil {
		t.Fatal(err)
	}
	if repo.Stage || repo.Device != "false" || filepath.Dir(repo.State) != filepath.Join(chdir, "metadata") {
		t.Fatalf("unexpected setup result: %+v", repo)
	}

	if err := run([]string{"setup", "--stage", "--", "false"}, &out); err != nil {
		t.Fatal(err)
	}
	repo, err = disk.Open("false")
	if err != nil || !repo.Stage {
		t.Fatalf("setup with an explicit false directory: repo=%+v err=%v", repo, err)
	}
}
