package engine

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestStorage(t *testing.T) {
	base := t.TempDir()
	for _, kill := range []bool{false, true} {
		r, checkpoint := Run(base, kill)
		if strings.Contains(r.String(), "FAIL") || checkpoint != kill {
			t.Fatal(r)
		}
		if kill {
			root, e := os.OpenRoot(r.Path)
			if e != nil {
				t.Fatal(e)
			}
			if e = validate(root, "receiver", "before"); e != nil {
				t.Fatal(e)
			}
			root.Close()
		}
		for i := 0; i < 2; i++ {
			if v := Recover(base); strings.Contains(v.String(), "FAIL") {
				t.Fatal(v)
			}
		}
		for _, peer := range []string{"receiver", "sender"} {
			if out, e := exec.Command("git", "-C", filepath.Join(r.Path, peer), "fsck", "--full").CombinedOutput(); e != nil {
				t.Fatal(string(out), e)
			}
			if out, e := exec.Command("git", "-C", filepath.Join(r.Path, peer), "diff", "--exit-code", "HEAD", "--", "note.txt").CombinedOutput(); e != nil {
				t.Fatal(string(out), e)
			}
		}
	}
}

func TestActualProcessDeath(t *testing.T) {
	if path := os.Getenv("PROBE_TEST_KILL_DIR"); path != "" {
		r, ready := Run(path, true)
		if !ready {
			t.Fatal(r)
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		return
	}
	base := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestActualProcessDeath$")
	cmd.Env = append(os.Environ(), "PROBE_TEST_KILL_DIR="+base)
	err := cmd.Run()
	var ex *exec.ExitError
	if !errors.As(err, &ex) || ex.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("expected killed process: %v", err)
	}
	report := Recover(base)
	if strings.Contains(report.String(), "FAIL") {
		t.Fatal(report)
	}
}
