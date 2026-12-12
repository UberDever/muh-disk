package replica

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

func openTest(t *testing.T, name string) *Repo {
	t.Helper()
	r, e := Open(t.TempDir(), name, &Journal{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(r.Close)
	return r
}
func peerFor(r *Repo) Peer {
	return Peer{Address: fmt.Sprintf("127.0.0.1:%d", r.Config().Port), ID: r.ID, Name: r.Config().Name}
}
func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func waitComplete(t *testing.T, r *Repo) {
	t.Helper()
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		h, o := r.Heads()
		if h != "" && o == h {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("checkpoint did not advance: %+v %+v", r.Transfers(), r.log.Events(r.Root, 20))
}
func TestCommitQuorumAndConflict(t *testing.T) {
	a, b, c := openTest(t, "phone"), openTest(t, "tablet"), openTest(t, "laptop")
	pa, pb, pc := peerFor(a), peerFor(b), peerFor(c)
	must(t, a.Peer(pb, false))
	must(t, a.Peer(pc, false))
	must(t, b.Peer(pa, false))
	payload := bytes.Repeat([]byte{0, 1, 7, 9}, 150000)
	must(t, a.Add("day.md", strings.NewReader("one\n")))
	must(t, a.Add("2026/sea.JPG", bytes.NewReader(payload)))
	must(t, a.Add("private.txt", strings.NewReader("draft")))
	must(t, a.Mark([]string{"day.md", "2026/sea.JPG"}, "Stage"))
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	var dst bytes.Buffer
	must(t, b.Read("2026/sea.JPG", &dst))
	if !bytes.Equal(dst.Bytes(), payload) {
		t.Fatal("wrong bytes")
	}
	dst.Reset()
	must(t, b.Read("day.md", &dst))
	if dst.String() != "one\n" {
		t.Fatal("wrong note")
	}
	if h, _ := c.Heads(); h != "" {
		t.Fatal("unselected peer received commit")
	}
	if e := b.Read("private.txt", &dst); e == nil {
		t.Fatal("published an unstaged draft")
	}
	for _, r := range []*Repo{a, b} {
		must(t, r.Add("day.md", strings.NewReader(r.Config().Name)))
		must(t, r.Mark([]string{"day.md"}, "Stage"))
		must(t, r.CommitSync(nil))
	}
	if e := a.Sync([]Peer{pb}); !errors.Is(e, gitdb.ErrConflict) {
		t.Fatalf("want conflict, got %v", e)
	}
	must(t, a.Resolve(2))
	must(t, a.Sync([]Peer{pb}))
	dst.Reset()
	must(t, a.Read("day.md", &dst))
	if dst.String() != "tablet" {
		t.Fatal(dst.String())
	}
	must(t, a.Mark([]string{"2026/sea.JPG"}, "Git remove"))
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	if e := b.Read("2026/sea.JPG", &dst); e == nil {
		t.Fatal("deleted blob visible")
	}
	_, e := os.Stat(filepath.Join(b.Root, "files", digest(payload)))
	must(t, e)
}
func TestPartialRetryAndCancel(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	blob := []byte("image")
	must(t, a.Add("x.png", bytes.NewReader(blob)))
	must(t, a.Mark([]string{"x.png"}, "Stage"))
	file := filepath.Join(a.blocks, blockID(blob))
	must(t, os.Remove(file))
	must(t, a.CommitSync([]Peer{pb}))
	b.Control([]string{"x.png"}, false)
	if j := b.Transfers(); len(j) != 1 || j[0].State != "Cancelled" {
		t.Fatal(j)
	}
	if _, old := b.Heads(); old != "" {
		t.Fatal("advanced past missing bytes")
	}
	_, e := putBlock(a.blocks, blob)
	must(t, e)
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	var got bytes.Buffer
	must(t, b.Read("x.png", &got))
	if !bytes.Equal(got.Bytes(), blob) {
		t.Fatal("retry content mismatch")
	}
}
func TestFixedTypes(t *testing.T) {
	for name, blob := range map[string]bool{"a.TXT": false, "a.JPG": true, "a.Md": false, "a.unknown": true} {
		_, got := FileType(name)
		if got != blob {
			t.Fatal(name)
		}
	}
}

func TestStagedRemovalChecksReviewedVersion(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	must(t, a.Add("day.md", strings.NewReader("first")))
	must(t, a.Mark([]string{"day.md"}, "Stage"))
	must(t, a.CommitSync([]Peer{pb}))
	must(t, b.Mark([]string{"day.md"}, "Git remove"))
	must(t, a.Add("day.md", strings.NewReader("replacement")))
	must(t, a.Mark([]string{"day.md"}, "Stage"))
	must(t, a.CommitSync([]Peer{pb}))
	if e := b.CommitSync(nil); e == nil {
		t.Fatal("removed an entry that changed after review")
	}
	must(t, b.Mark([]string{"day.md"}, "Discard"))
	var got bytes.Buffer
	must(t, b.Read("day.md", &got))
	if got.String() != "replacement" {
		t.Fatal(got.String())
	}
}

func TestIndependentFirstCommits(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	for _, r := range []*Repo{a, b} {
		p := r.Config().Name + ".md"
		must(t, r.Add(p, strings.NewReader(p)))
		must(t, r.Mark([]string{p}, "Stage"))
		must(t, r.CommitSync(nil))
	}
	must(t, a.Sync([]Peer{pb}))
	for _, r := range []*Repo{a, b} {
		files, e := r.Review()
		must(t, e)
		if len(files) != 2 {
			t.Fatal(files)
		}
	}
}

func TestRestartReconstructsMissingTransfer(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	payload := []byte("photo bytes")
	must(t, a.Add("new.jpg", bytes.NewReader(payload)))
	must(t, a.Mark([]string{"new.jpg"}, "Stage"))
	must(t, os.Remove(filepath.Join(a.blocks, blockID(payload))))
	must(t, a.CommitSync([]Peer{pb}))
	b.Control([]string{"new.jpg"}, false)
	b.Close()
	_, e := putBlock(a.blocks, payload)
	must(t, e)
	again, e := Open(b.Root, "tablet", &Journal{})
	must(t, e)
	defer again.Close()
	waitComplete(t, again)
	var data bytes.Buffer
	must(t, again.Read("new.jpg", &data))
	if !bytes.Equal(data.Bytes(), payload) {
		t.Fatal("restart produced different bytes")
	}
}
func TestManualNoteMerge(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	for _, r := range []*Repo{a, b} {
		must(t, r.Add("one.md", strings.NewReader(r.Config().Name)))
		must(t, r.Mark([]string{"one.md"}, "Stage"))
		must(t, r.CommitSync(nil))
	}
	if e := a.Sync([]Peer{pb}); !errors.Is(e, gitdb.ErrConflict) {
		t.Fatal(e)
	}
	local, peer, e := a.NoteVersions("one.md")
	must(t, e)
	must(t, a.ResolveEdited(1, map[string][]byte{"one.md": []byte(local + " and " + peer)}))
	must(t, a.Sync([]Peer{pb}))
	var got bytes.Buffer
	must(t, b.Read("one.md", &got))
	if got.String() != "phone and tablet" {
		t.Fatal(got.String())
	}
}
