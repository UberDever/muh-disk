package gitstore

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFutureRegistryLeavesPeerRefsAndCheckoutIntact(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git CLI needed to construct a future-format fixture")
	}
	source, target := repo(t), repo(t)
	snapshot(t, source, "note", "old")
	check(t, transfer(t, source, target))
	before, err := Head(target)
	check(t, err)
	// A foreign writer is independent of muh-disk's version gate.
	record := ".muh-disk/deleted/" + strings.Repeat("a", 64) + ".sexp"
	write(t, source, record, "# muh-disk-format 2\n(d 1:B)")
	write(t, source, "note", "new")
	run := func(root string, args ...string) []byte {
		t.Helper()
		cmd := exec.Command(git, append([]string{"-C", root, "-c", "user.name=test", "-c", "user.email=test@example.org"}, args...)...)
		data, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	run(source, "add", ".")
	run(source, "commit", "-m", "future")
	future := strings.TrimSpace(string(run(source, "rev-parse", "HEAD")))
	pack := run(source, "pack-objects", "--all", "--stdout")
	requireReject := func(err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "metadata format \"2\"") {
			t.Fatalf("missing format error: %v", err)
		}
	}
	requireReject(Open(source))
	var output bytes.Buffer
	requireReject(Export(source, &output))
	requireReject(Integrate(target, "peer", future, bytes.NewReader(pack)))
	requireReject(IntegrateScheduled(target, "peer", future, bytes.NewReader(pack), nil))
	head, err := Head(target)
	check(t, err)
	if head != before || strings.TrimSpace(string(run(target, "rev-parse", trackingRef("peer")))) != before || read(t, target, "note") != "old" {
		t.Fatal("future metadata changed the repository")
	}
	if _, err = os.Stat(filepath.Join(target, record)); !os.IsNotExist(err) {
		t.Fatal("unexpected worktree record", err)
	}
}
