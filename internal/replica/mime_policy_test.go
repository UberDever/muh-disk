package replica

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryMIMEPairingAndTransfer(t *testing.T) {
	makeRepo := func(rules string) *Repo {
		r, err := CreateFolder(t.TempDir(), t.TempDir(), rules, &Journal{})
		must(t, err)
		t.Cleanup(r.Close)
		return r
	}
	a := makeRepo(" text/* , image/webp ")
	b := makeRepo("IMAGE/WEBP,text/*")
	c := makeRepo(DefaultMIMERules)
	ia, _ := a.Invitation()
	ib, _ := b.Invitation()
	ic, _ := c.Invitation()
	must(t, a.PairInvitation("tablet", ib))
	must(t, b.PairInvitation("phone", ia))
	if err := a.PairInvitation("wrong", ic); err == nil || len(a.Config().Peers) != 1 {
		t.Fatal("paired unequal rules")
	}
	pa := peerFor(a)
	pc := peerFor(c)
	// Even a manually installed saved peer must fail the wire-level check.
	must(t, c.Peer(pa, false))
	if _, _, err := a.request(a.ctx, pc, "GET", "/v3/head", "", nil, 1024); err == nil || !strings.Contains(err.Error(), "MIME rules differ") {
		t.Fatal(err)
	}
	files := map[string][]byte{"letters.txt": []byte("a blob"), "inline.pdf": {0, 1, 128, 255}, "extra.webp": {7, 8, 9}}
	for name, data := range files {
		must(t, os.WriteFile(filepath.Join(a.Folder, name), data, 0600))
	}
	must(t, a.SelectAll())
	must(t, a.SubmitSelection())
	must(t, a.CommitSync(a.Config().Peers))
	waitComplete(t, b)
	entries := registry(t, b)
	for name, want := range files {
		data, err := os.ReadFile(filepath.Join(b.Folder, name))
		must(t, err)
		if !bytes.Equal(data, want) {
			t.Fatal(name)
		}
		_, blob, err := b.parseNode(name, entries[name])
		must(t, err)
		if blob != (name != "inline.pdf") {
			t.Fatal(name, blob)
		}
	}
}

func TestMIMEPolicySurvivesReattach(t *testing.T) {
	root, folder := t.TempDir(), t.TempDir()
	r, err := CreateFolder(root, folder, "", &Journal{})
	must(t, err)
	r.Close()
	if r, err = CreateFolder(t.TempDir(), folder, DefaultMIMERules, &Journal{}); err == nil {
		r.Close()
		t.Fatal("overwrote existing rules")
	}
	r, err = OpenFolder(t.TempDir(), folder, &Journal{})
	must(t, err)
	_, blob := r.FileType("image.png")
	r.Close()
	if blob {
		t.Fatal("lost explicit empty list")
	}
	must(t, os.Remove(filepath.Join(folder, ".muh-disk", "mime-rules")))
	if r, err = OpenFolder(root, folder, &Journal{}); err == nil {
		r.Close()
		t.Fatal("silently accepted missing policy")
	}
}

func TestMIMECompatibilityPresets(t *testing.T) {
	policy, err := newMIMEPolicy("application/a2l")
	must(t, err)
	typ, blob := policy.FileType("data.a2l")
	if !blob || typ != "application/a2l" {
		t.Fatal(typ, blob)
	}
	r, err := CreateFolder(t.TempDir(), t.TempDir(), "legacy", &Journal{})
	must(t, err)
	defer r.Close()
	other := openTest(t, "old")
	invite, _ := other.Invitation()
	must(t, r.PairInvitation("old", invite))
	if _, blob := r.FileType("a.pdf"); !blob {
		t.Fatal("lost legacy blob rule")
	}
}

func TestDefaultBlobFormats(t *testing.T) {
	policy, err := newMIMEPolicy(DefaultMIMERules)
	must(t, err)
	for _, ext := range strings.Fields("PDF zip gz tar tar.gz tgz 7z rar xz zst bz2 bz3 cpio lha lzh cab jar apk cbz cbr jpg mp4 mp3") {
		if typ, blob := policy.FileType("folder/file." + ext); !blob {
			t.Errorf("%s (%s) classified as inline", ext, typ)
		}
	}
	for _, ext := range strings.Fields("txt md json yaml xml") {
		if _, blob := policy.FileType("note." + ext); blob {
			t.Errorf("%s classified as a blob", ext)
		}
	}
}
