package replica

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestConcurrentFirstIdentity(t *testing.T) {
	root := t.TempDir()
	var wg sync.WaitGroup
	keys := make([][]byte, 12)
	for i := range keys {
		wg.Go(func() {
			// Exercise simultaneous attempts to publish a newly generated key.
			var err error
			keys[i], err = createIdentity(filepath.Join(root, "identity.pem"))
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	key, err := os.ReadFile(filepath.Join(root, "identity.pem"))
	must(t, err)
	for _, k := range keys {
		if !bytes.Equal(k, key) {
			t.Fatal("a second first open replaced the peer identity")
		}
	}
}

func TestRetryFolderAfterIdentitySetupFails(t *testing.T) {
	folder, failedRoot := t.TempDir(), t.TempDir()
	log := new(Journal)
	must(t, os.WriteFile(filepath.Join(folder, "note.txt"), []byte("keep me"), 0600))
	// Fail at the identity step, after the shared Git registry has been created.
	must(t, os.Mkdir(filepath.Join(failedRoot, "identity.pem"), 0700))
	if r, err := OpenFolder(failedRoot, folder, log); err == nil {
		r.Close()
		t.Fatal("folder opened without a usable identity")
	} else if !strings.Contains(err.Error(), "load peer identity") {
		t.Fatal(err)
	}
	headPath := filepath.Join(folder, ".muh-disk", "registry.git", "HEAD")
	before, err := os.Stat(headPath)
	must(t, err)

	// The folder picker allocates a new private root on the next attempt.
	root := t.TempDir()
	r, err := OpenFolder(root, folder, log)
	must(t, err)
	id := r.ID
	r.Close()
	r, err = OpenFolder(root, folder, log)
	must(t, err)
	defer r.Close()
	after, err := os.Stat(headPath)
	must(t, err)
	if !os.SameFile(before, after) || id == "" || r.ID != id {
		t.Fatal("retry replaced the shared registry or reopening changed the peer ID")
	}
	wantFile(t, r, "note.txt", "keep me")
}

func TestUpdateKeepsPairedInvitation(t *testing.T) {
	dir, folder := t.TempDir(), filepath.Join(t.TempDir(), "photos")
	root := filepath.Join(dir, "phone")
	log := new(Journal)
	phone, err := OpenFolder(root, folder, log)
	must(t, err)
	tablet := openTest(t, "tablet")
	original, remote := peerFor(phone), peerFor(tablet)
	must(t, phone.Peer(remote, false))
	must(t, tablet.Peer(original, false))
	must(t, phone.Sync([]Peer{remote}))
	cfg := phone.Config()
	phone.Close()

	// Reproduce the 0.3.7 layout: the key and port lived in separate files.
	must(t, writeJSON(filepath.Join(root, "repo.json"), cfg))
	if err := os.Remove(filepath.Join(root, "pairing.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, step := range []string{"upgrade", "old settings", "missing legacy key", "missing catalog file"} {
		switch step {
		case "old settings":
			stale := cfg
			stale.Port, stale.Peers, stale.Session = 0, nil, nil
			must(t, writeJSON(filepath.Join(root, "repo.json"), stale))
		case "missing legacy key":
			must(t, os.Remove(filepath.Join(root, "identity.pem")))
		case "missing catalog file":
			must(t, os.Remove(filepath.Join(root, "repo.json")))
		}
		active, _, err := OpenRegistered(dir, log)
		must(t, err)
		phone = active[root]
		if phone == nil {
			t.Fatalf("%s: saved repository disappeared", step)
		}
		func() {
			defer phone.Close()
			got := phone.Config()
			if peerFor(phone) != original || len(got.Peers) != 1 || got.Peers[0] != remote || len(got.Session) != 1 || got.Session[0] != remote.ID {
				t.Fatalf("%s: saved invitation, trust or selection changed", step)
			}
			must(t, tablet.Sync([]Peer{original}))
			must(t, phone.Sync([]Peer{remote}))
		}()
	}
	info, err := os.Stat(filepath.Join(root, "pairing.json"))
	must(t, err)
	if info.Mode().Perm()&0077 != 0 {
		t.Fatal("private pairing is accessible to other users")
	}
	if _, err := os.Stat(filepath.Join(folder, ".muh-disk", "pairing.json")); !os.IsNotExist(err) {
		t.Fatal("pairing must stay outside the shared repository")
	}
}

func TestLegacyRegistrationWithMissingKeyStaysOffline(t *testing.T) {
	root, folder := t.TempDir(), filepath.Join(t.TempDir(), "photos")
	log := new(Journal)
	r, err := OpenFolder(root, folder, log)
	must(t, err)
	cfg := r.Config()
	r.Close()
	must(t, writeJSON(filepath.Join(root, "repo.json"), cfg))
	for _, file := range []string{"identity.pem", "pairing.json"} {
		if err := os.Remove(filepath.Join(root, file)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	r, err = OpenFolder(root, folder, log)
	if r != nil {
		r.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "peer identity") {
		t.Fatalf("opening a paired registration with no key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "identity.pem")); !os.IsNotExist(err) {
		t.Fatal("opening the folder created a replacement key", err)
	}
}
