package engine

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestExplicitPortConflictPrecedesRepositoryCreation(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	check(t, err)
	defer ln.Close()
	root := filepath.Join(t.TempDir(), "new")
	err = CreateWithRegistry(root, "new", ln.Addr().(*net.TCPAddr).Port, "full", nil)
	if err == nil {
		t.Fatal("accepted occupied port")
	}
	if _, err = os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("failed creation left a worktree", err)
	}
}

func TestUnchangedSavedPortOnReEnrollment(t *testing.T) {
	e := testRepo(t, "existing")
	port := e.view().Port
	other := port - 1
	if err := CreateWithRegistry(e.root, "existing", other, "full", nil); err == nil {
		t.Fatal("existing port override should require repo update")
	}
	check(t, CreateWithRegistry(e.root, "existing", 0, "full", nil))
	if saved, err := readRecord(e.statePath); err != nil || saved.Port != port {
		t.Fatalf("changed stored port %d, %v", saved.Port, err)
	}
}

func TestAutomaticPortSkipsOccupiedDefault(t *testing.T) {
	ln, err := net.Listen("tcp", ":4771")
	if err != nil {
		t.Skipf("cannot reserve default port for this test: %v", err)
	}
	defer ln.Close()
	root := filepath.Join(t.TempDir(), "new")
	check(t, CreateWithRegistry(root, "new", 0, "full", nil))
	e := openTestRepo(t, root)
	defer e.Close()
	if e.view().Port <= DefaultPort {
		t.Fatalf("expected fallback after %d, got %d", DefaultPort, e.view().Port)
	}
}

func TestUserRequestedRepairOfDuplicateLegacyPorts(t *testing.T) {
	a, b := testRepo(t, "existing-a"), testRepo(t, "existing-b")
	legacy := a.view().Port
	check(t, b.update(func(s *record) { s.Port = legacy }))
	a.Close()
	b.Close()
	roots := []string{a.root, b.root}
	check(t, CreateWithRegistry(b.root, "existing", 0, "full", roots))
	before, err := readRecord(b.statePath)
	if err != nil || before.Port != legacy {
		t.Fatalf("legacy port silently replaced: %d %v", before.Port, err)
	}
	check(t, SetListenPort(b.root, 0, roots))
	after, err := readRecord(b.statePath)
	if err != nil || after.Port == legacy || after.Port < DefaultPort {
		t.Fatalf("repaired port %d %v", after.Port, err)
	}
	unchanged, err := readRecord(a.statePath)
	if err != nil || unchanged.Port != legacy {
		t.Fatalf("changed other repo: %d %v", unchanged.Port, err)
	}
}
