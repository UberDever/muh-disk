package replica

import (
	"os"
	"path/filepath"
	"testing"
)

func TestForgetDeletedFolderAndUsePathAgain(t *testing.T) {
	catalog, volume := t.TempDir(), t.TempDir()
	root, folder := filepath.Join(catalog, "old"), filepath.Join(volume, "test5")
	log := new(Journal)
	old, err := OpenFolder(root, folder, log)
	must(t, err)
	oldID := old.ID
	old.Close()
	must(t, os.RemoveAll(folder))
	active, inactive, err := OpenRegistered(catalog, log)
	must(t, err)
	if len(active) != 0 || inactive[root].Folder != folder {
		t.Fatalf("missing folder not listed for recovery: %v", inactive)
	}
	must(t, ForgetRegistration(catalog, root))
	must(t, ForgetRegistration(catalog, root))
	_, inactive, err = OpenRegistered(catalog, log)
	must(t, err)
	if len(inactive) != 0 {
		t.Fatal("forgotten entry returned on restart")
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatal("forget touched the missing shared folder", err)
	}
	fresh, err := OpenFolder(filepath.Join(catalog, "new"), folder, log)
	must(t, err)
	defer fresh.Close()
	if fresh.ID == oldID {
		t.Fatal("fresh repo reused forgotten pairing")
	}
}

func TestForgetTargetsRegistrationOnly(t *testing.T) {
	catalog, shared := t.TempDir(), t.TempDir()
	root := filepath.Join(catalog, "gone")
	must(t, os.MkdirAll(root, 0700))
	other := filepath.Join(catalog, "other")
	must(t, os.MkdirAll(other, 0700))
	for _, p := range []string{filepath.Join(shared, "photo.jpg"), filepath.Join(shared, "repo.json"), filepath.Join(root, "legacy-payload"), filepath.Join(root, "repo.json"), filepath.Join(other, "repo.json")} {
		must(t, os.WriteFile(p, []byte("keep"), 0600))
	}
	if err := ForgetRegistration(catalog, shared); err == nil {
		t.Fatal("accepted a shared folder as a registration")
	}
	must(t, ForgetRegistration(catalog, root))
	for _, p := range []string{filepath.Join(shared, "photo.jpg"), filepath.Join(shared, "repo.json"), filepath.Join(root, "legacy-payload"), filepath.Join(other, "repo.json")} {
		b, err := os.ReadFile(p)
		must(t, err)
		if string(b) != "keep" {
			t.Fatal(p)
		}
	}
}

func TestFolderPickerUsesRegistrationForChosenPath(t *testing.T) {
	entries := InactiveRegistrations{"missing": {Folder: "/photos/old"}, "another": {Folder: "/photos/other"}, "legacy": {}}
	for _, tc := range []struct{ selected, folder, want string }{
		{"missing", "/photos/old", "missing"}, {"missing", "/photos/new", ""}, {"missing", "/photos/other", "another"},
		{"", "/photos/old", "missing"}, {"legacy", "/photos/new", "legacy"},
	} {
		got, err := entries.ForFolder(tc.selected, tc.folder)
		must(t, err)
		if got != tc.want {
			t.Fatalf("%v: got %q", tc, got)
		}
	}
	if _, err := entries.ForFolder("legacy", "/photos/other"); err == nil {
		t.Fatal("migration took another registration's folder")
	}
}
