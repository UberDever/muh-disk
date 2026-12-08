package content

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ipfs/go-cid"
)

func staged(t *testing.T, n *Node, data []byte) string {
	t.Helper()
	cid, err := n.Stage(t.Context(), bytes.NewReader(data))
	check(t, err)
	return cid
}
func cached(t *testing.T, n *Node, data []byte) string {
	t.Helper()
	cid, err := n.Add(t.Context(), bytes.NewReader(data))
	check(t, err)
	return cid
}
func localRead(t *testing.T, n *Node, cid string, want []byte) {
	t.Helper()
	var got bytes.Buffer
	if err := n.Write(t.Context(), cid, &got, nil); err != nil || !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("read %s: %v (bytes %d)", cid, err, got.Len())
	}
}
func rawCID(t *testing.T, b []byte) cid.Cid {
	t.Helper()
	key, err := Hash(t.Context(), bytes.NewReader(b))
	check(t, err)
	id, _ := cid.Decode(key)
	return id
}

func TestIndependentStagesGatewayAndRestart(t *testing.T) {
	srcDir := t.TempDir()
	n := testNode(t, srcDir)
	a, b, c := blockPayload(1), blockPayload(1, 2), blockPayload(1, 3)
	bkey, ckey := staged(t, n, b), staged(t, n, c)
	sender := testNode(t, srcDir)
	receiver := testNode(t, t.TempDir())
	peer := servePaired(t, sender, receiver)

	// An original receiver (no root query) can still request individual blocks.
	resp, err := receiver.request(t.Context(), peer, "GET", "/ipfs/"+rawCID(t, a).String()+"?format=raw", nil)
	check(t, err)
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || !bytes.Equal(raw, a) {
		t.Fatalf("old gateway client: %v", err)
	}
	var pulled bytes.Buffer
	if err := receiver.Write(t.Context(), bkey, &pulled, []Peer{peer}); err != nil || !bytes.Equal(pulled.Bytes(), b) {
		t.Fatalf("staged pull: %v", err)
	}

	// A reader holding the existing inode survives a concurrent replacement
	// and drop through an independent Node opened on the same repo.
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { err := n.Write(t.Context(), bkey, w, nil); w.CloseWithError(err); done <- err }()
	first := make([]byte, 1)
	if _, err := io.ReadFull(r, first); err != nil {
		t.Fatal(err)
	}
	staged(t, sender, b)
	check(t, sender.DropStage(t.Context(), bkey))
	rest, err := io.ReadAll(r)
	r.Close()
	if err != nil || !bytes.Equal(append(first, rest...), b) {
		t.Fatalf("concurrent read: %v", err)
	}
	check(t, <-done)
	if yes, err := n.HasStage(bkey); err != nil || yes {
		t.Fatalf("still staged: %t %v", yes, err)
	}
	check(t, sender.DropStage(t.Context(), bkey))
	localRead(t, n, ckey, c)
	localRead(t, n, rawCID(t, a).String(), a)
	if err := n.Write(t.Context(), bkey, io.Discard, nil); err == nil {
		t.Fatal("dropped staged root still readable")
	}
	if _, err := os.Stat(n.blockPath(rawCID(t, a))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stage leaked into ordinary cache:", err)
	}
}

func TestStageExpectedDiscardsChangedSource(t *testing.T) {
	n := testNode(t, t.TempDir())
	expected := rawCID(t, []byte("reviewed")).String()
	replacement := []byte("edited during review")
	if err := n.StageExpected(t.Context(), expected, bytes.NewReader(replacement)); err == nil {
		t.Fatal("accepted changed file")
	}
	if entries, err := os.ReadDir(n.staging); err != nil || len(entries) != 0 {
		t.Fatalf("unapproved archive survived: %v %v", entries, err)
	}
}

func TestCorruptStageAndAbandonedBuild(t *testing.T) {
	n := testNode(t, t.TempDir())
	key := staged(t, n, []byte("stage payload marker"))
	check(t, n.VerifyStage(t.Context(), key))
	archive, err := os.ReadFile(n.stagePath(key))
	check(t, err)
	i := bytes.Index(archive, []byte("stage payload marker"))
	if i == -1 {
		t.Fatal("expected raw UnixFS block")
	}
	archive[i] ^= 1
	check(t, os.WriteFile(n.stagePath(key), archive, 0600))
	if err := n.VerifyStage(t.Context(), key); !errors.Is(err, errCorrupt) {
		t.Fatalf("accepted corrupted stage: %v", err)
	}
	abandoned := filepath.Join(n.staging, ".building-abandoned")
	check(t, os.WriteFile(abandoned, []byte{1}, 0600))
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { _, err := n.Stage(t.Context(), r); r.Close(); done <- err }()
	if _, err := w.Write([]byte("still building")); err != nil {
		t.Fatal(err)
	}
	testNode(t, filepath.Dir(n.staging)) // reaps only the abandoned build
	if _, err := os.Stat(abandoned); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale build kept:", err)
	}
	w.Close()
	check(t, <-done)
}

func TestMigrationPreservesPacksPartialAndOtherRoots(t *testing.T) {
	n := testNode(t, t.TempDir())
	out1, out2 := blockPayload(1, 2), blockPayload(2, 3)
	partial, other := blockPayload(2, 4), blockPayload(3, 5)
	o1, o2 := cached(t, n, out1), cached(t, n, out2)
	incomplete := cached(t, n, partial)
	unknown := cached(t, n, other)
	pack := cached(t, n, blockPayload(1)) // a whole preserved pack equal to an outgoing leaf
	solo := cached(t, n, []byte("outgoing unique bytes"))
	check(t, os.Remove(n.blockPath(rawCID(t, blockPayload(4)))))
	for range 2 {
		check(t, n.MigrateLegacyStages(t.Context(), []string{o1, o2, solo, incomplete}, []string{pack, incomplete}))
	}
	for _, s := range []string{o1, o2, solo} {
		check(t, n.VerifyStage(t.Context(), s))
		id, _ := cid.Decode(s)
		if _, err := os.Stat(n.blockPath(id)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("obsolete global root %s retained: %v", s, err)
		}
		check(t, n.DropStage(t.Context(), s))
	}
	if yes, err := n.HasStage(incomplete); err != nil || yes {
		t.Fatalf("incomplete old stage marked durable: %v %v", yes, err)
	}
	if _, err := n.localBlock(rawCID(t, blockPayload(2))); err != nil {
		t.Fatal("removed verified partial block:", err)
	}
	localRead(t, n, pack, blockPayload(1))
	localRead(t, n, unknown, other)
	if err := n.Write(t.Context(), solo, io.Discard, nil); err == nil {
		t.Fatal("unique expired bytes retained")
	}
	if err := n.DropStage(t.Context(), "../../"+strings.Repeat("x", 5)); err == nil {
		t.Fatal("path accepted as CID")
	}
}
