package replica

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testDevice(t *testing.T, dir string) *Device {
	t.Helper()
	d, err := OpenDevice(dir, new(Journal), false)
	must(t, err)
	t.Cleanup(d.Close)
	return d
}
func deviceFolder(t *testing.T, d *Device, name string) *Repo {
	t.Helper()
	rules := DefaultMIMERules
	r, err := d.OpenFolder(filepath.Join(d.host.Root, RandomID()), filepath.Join(t.TempDir(), name), false, &rules)
	must(t, err)
	t.Cleanup(r.Close)
	return r
}
func pairDevices(t *testing.T, a, b *Device) {
	t.Helper()
	first, _ := a.Invitation()
	second, _ := b.Invitation()
	must(t, a.Pair("tablet", second))
	must(t, b.Pair("phone", first))
}

func TestPairOnceForNineRepositories(t *testing.T) {
	a, b := testDevice(t, t.TempDir()), testDevice(t, t.TempDir())
	pairDevices(t, a, b)
	invite, _ := a.Invitation()
	var repos []*Repo
	for range 9 {
		// A local display name cannot be a route key.
		r := deviceFolder(t, a, "photos")
		repos = append(repos, r)
		if got, _ := r.Invitation(); got != invite || r.ID != a.host.ID || r.Config().Port != a.state.Load().Port {
			t.Fatal("extra listener or identity")
		}
		if _, err := os.Stat(filepath.Join(r.Root, "identity.pem")); !os.IsNotExist(err) {
			t.Fatal("per-repo key")
		}
	}
	offers, err := b.Offers(t.Context(), a.host.ID)
	must(t, err)
	if len(offers) != 0 {
		t.Fatal("pairing exposed repositories")
	}
	must(t, a.Rename("my phone"))
	ids := map[string]bool{}
	for i, r := range repos {
		cfg := r.Config()
		if cfg.Device != "my phone" || ids[cfg.RepositoryID] || cfg.RepositoryID == "" {
			t.Fatal(cfg)
		}
		ids[cfg.RepositoryID] = true
		if i < 2 {
			putFile(t, r, "dir/same.jpg", fmt.Sprintf("photo%d", i))
			putFile(t, r, "same.txt", fmt.Sprintf("note%d", i))
			must(t, r.SelectAll())
			must(t, r.SubmitSelection())
			must(t, r.CommitSync(nil))
			waitComplete(t, r)
			must(t, r.Share(b.host.ID, true))
		}
	}
	offers, err = b.Offers(t.Context(), a.host.ID)
	must(t, err)
	if len(offers) != 2 {
		t.Fatal(offers)
	}
	var receivers []*Repo
	for _, o := range offers {
		index := 0
		if o.ID == repos[1].Config().RepositoryID {
			index = 1
		}
		dst, err := b.Accept(filepath.Join(b.host.Root, RandomID()), filepath.Join(t.TempDir(), "renamed"), a.host.ID, o)
		must(t, err)
		t.Cleanup(dst.Close)
		receivers = append(receivers, dst)
		if dst.Config().RepositoryID != o.ID || dst.BlobRules() != repos[index].BlobRules() {
			t.Fatal("wrong share")
		}
		must(t, dst.Sync(dst.Config().Peers))
		waitComplete(t, dst)
		wantFile(t, dst, "dir/same.jpg", fmt.Sprintf("photo%d", index))
		wantFile(t, dst, "same.txt", fmt.Sprintf("note%d", index))
	}
	receivers[0].Close()
	must(t, receivers[1].Sync(receivers[1].Config().Peers))
	must(t, a.Unpair(b.host.ID))
	for _, r := range repos {
		if len(r.Config().Peers) != 0 {
			t.Fatal("unpair retained a grant")
		}
	}
	pairDevices(t, a, b)
	offers, err = b.Offers(t.Context(), a.host.ID)
	must(t, err)
	if len(offers) != 0 {
		t.Fatal("pairing restored revoked grants")
	}
}

func TestDeviceRevokeOnOpenConnectionAndRestart(t *testing.T) {
	dir := t.TempDir()
	a, b := testDevice(t, dir), testDevice(t, t.TempDir())
	pairDevices(t, a, b)
	invite, _ := a.Invitation()
	r := deviceFolder(t, a, "photos")
	must(t, r.Share(b.host.ID, true))
	offers, err := b.Offers(t.Context(), a.host.ID)
	must(t, err)
	o := offers[0]
	dst, err := b.Accept(filepath.Join(b.host.Root, RandomID()), t.TempDir(), a.host.ID, o)
	must(t, err)
	defer dst.Close()
	peer := dst.Config().Peers[0]
	pool := make(blockPool)
	defer pool.close()
	ctx := context.WithValue(t.Context(), blockPoolKey{}, pool)
	_, _, err = dst.request(ctx, peer, "GET", "/v3/tip?discover", "", nil, 1024)
	must(t, err)
	must(t, r.Share(b.host.ID, false))
	for _, endpoint := range []string{"/v3/head", "/v3/tip?discover", "/ipfs/" + blockID([]byte("private"))} {
		_, _, err = dst.request(ctx, peer, "GET", endpoint, "", nil, 1024)
		var status *peerResponseError
		if !errors.As(err, &status) || status.code != 403 {
			t.Fatalf("%s after revoke: %v", endpoint, err)
		}
	}
	must(t, r.Share(b.host.ID, true))
	must(t, a.Rename("phone"))
	r.Close()
	a.Close()
	a = testDevice(t, dir)
	reopened, err := a.OpenFolder(r.Root, r.Folder, false, nil)
	must(t, err)
	defer reopened.Close()
	if got, _ := reopened.Invitation(); got != invite || reopened.Config().RepositoryID != o.ID || reopened.Config().Device != "phone" || !allowed(reopened.Config(), b.host.ID) {
		t.Fatal("lost saved device or access")
	}
	if err := a.Pair("old", invite+"#"+strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted a legacy invitation")
	}
}

func TestUpgradeSeparatesTrustFromRepositoryData(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, RandomID())
	legacy, err := CreateFolder(root, t.TempDir(), DefaultMIMERules, new(Journal))
	must(t, err)
	must(t, legacy.Peer(Peer{Address: "127.0.0.1:1234", ID: strings.Repeat("a", 64)}, false))
	putFile(t, legacy, "note.txt", "preserve")
	must(t, legacy.StageAll())
	must(t, legacy.CommitSync(nil))
	waitComplete(t, legacy)
	head, old := legacy.Heads()
	legacy.Close()
	d := testDevice(t, dir)
	for range 2 {
		r, err := d.OpenFolder(root, legacy.Folder, false, nil)
		must(t, err)
		if h, o := r.Heads(); h != head || o != old || r.ID == legacy.ID || len(r.Config().Peers) != 0 || len(d.Peers()) != 0 {
			t.Fatal("migration lost data or inherited trust")
		}
		wantFile(t, r, "note.txt", "preserve")
		r.Close()
	}
}

func TestDeviceMesh(t *testing.T) {
	var devices []*Device
	for range 4 {
		d := testDevice(t, t.TempDir())
		for _, other := range devices {
			pairDevices(t, d, other)
		}
		devices = append(devices, d)
	}
	source := devices[0]
	for i := range 9 {
		r := deviceFolder(t, source, fmt.Sprintf("repo%d", i))
		for _, dst := range devices[1:] {
			must(t, r.Share(dst.host.ID, true))
		}
	}
	for _, dst := range devices[1:] {
		offers, err := dst.Offers(t.Context(), source.host.ID)
		must(t, err)
		if len(offers) != 9 {
			t.Fatal(offers)
		}
		for _, o := range offers {
			r, err := dst.Accept(filepath.Join(dst.host.Root, RandomID()), filepath.Join(t.TempDir(), o.Name), source.host.ID, o)
			must(t, err)
			t.Cleanup(r.Close)
			for _, other := range devices[1:] {
				if dst != other {
					must(t, r.Share(other.host.ID, true))
				}
			}
		}
	}
	for _, dst := range devices {
		if len(dst.Peers()) != 3 {
			t.Fatal("expected three paired devices")
		}
		for _, peer := range dst.Peers() {
			offers, err := dst.Offers(t.Context(), peer.ID)
			must(t, err)
			if len(offers) != 9 {
				t.Fatal(offers)
			}
			for _, o := range offers {
				if dst.routes[o.ID] == nil {
					t.Fatal("wrong repository ID", o)
				}
			}
		}
	}
}

func TestDeviceRejectsDuplicateAndMissingID(t *testing.T) {
	a, b := testDevice(t, t.TempDir()), testDevice(t, t.TempDir())
	pairDevices(t, a, b)
	src := deviceFolder(t, a, "notes")
	must(t, src.Share(b.host.ID, true))
	offers, err := b.Offers(t.Context(), a.host.ID)
	must(t, err)
	dst, err := b.Accept(filepath.Join(b.host.Root, RandomID()), t.TempDir(), a.host.ID, offers[0])
	must(t, err)
	dst.Close()
	if _, err := b.Accept(filepath.Join(b.host.Root, RandomID()), t.TempDir(), a.host.ID, offers[0]); err == nil {
		t.Fatal("accepted duplicate of closed repository")
	}
	must(t, os.Remove(filepath.Join(dst.store, "repository-id")))
	if _, err := b.OpenFolder(dst.Root, dst.Folder, false, nil); err == nil {
		t.Fatal("reused grant after identity disappeared")
	}
}
