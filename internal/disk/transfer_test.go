package disk

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func transferPair(t *testing.T) (*Repo, *Repo, delivery, string) {
	t.Helper()
	base := sandbox(t)
	a := setupTest(t, filepath.Join(base, "a"))
	b := setupTest(t, filepath.Join(base, "b"))
	if e := a.Peer("b", b.Root); e != nil {
		t.Fatal(e)
	}
	content := strings.Repeat("1234567890", transferChunk/5)
	put(t, a.Root, "media/disk.jpg", content)
	if _, e := a.Commit(nil, nil); e != nil {
		t.Fatal(e)
	}
	ids, e := a.jobIDs()
	if e != nil || len(ids) != 1 {
		t.Fatal(ids, e)
	}
	j, e := a.readJob(ids[0])
	if e != nil {
		t.Fatal(e)
	}
	return a, b, j, content
}
func TestPartialDeliveryControls(t *testing.T) {
	a, b, j, content := transferPair(t)
	n, done, e := exchange(j, "chunk", []byte(content[:transferChunk]))
	if e != nil || done || n != transferChunk {
		t.Fatal(n, done, e)
	}
	state, e := b.Status()
	if e != nil || !strings.Contains(state, "in-progress "+number(n)+"/"+number(j.Size)+" bytes") {
		t.Fatalf("receiver progress: %s %v", state, e)
	}
	if _, _, e = exchange(j, "chunk", []byte("duplicate")); e == nil {
		t.Fatal("accepted duplicate chunk")
	}
	if e = a.Control("pause", j.id); e != nil {
		t.Fatal(e)
	}
	if e = a.Work(); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(b.Root, j.Path)); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	if e = a.Control("resume", j.id); e != nil {
		t.Fatal(e)
	}
	// A fresh worker reconciles the receiver's unacknowledged progress.
	a, e = Open(a.Root)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Work(); e != nil {
		t.Fatal(e)
	}
	if get(t, b.Root, j.Path) != content {
		t.Fatal("wrong delivery")
	}
	// A new attempt skips identical destinations, even after losing its source.
	if e = os.Remove(filepath.Join(a.Root, j.Path)); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(filepath.Join(a.State, "stage", j.Hash)); e != nil {
		t.Fatal(e)
	}
	if e = a.Control("retry", j.id); e != nil {
		t.Fatal(e)
	}
	if e = a.Work(); e != nil {
		t.Fatal(e)
	}
	current, e := a.readJob(j.id)
	if e != nil || current.state != "complete" || current.offset != j.Size {
		t.Fatal(current, e)
	}
}
func TestCorruptDeliveryRetry(t *testing.T) {
	a, b, j, content := transferPair(t)
	bad := []byte(content[:transferChunk])
	bad[0] ^= 1
	if _, _, e := exchange(j, "chunk", bad); e != nil {
		t.Fatal(e)
	}
	if e := a.Work(); e != nil {
		t.Fatal(e)
	}
	current, e := a.readJob(j.id)
	if e != nil || !strings.Contains(current.problem, "verification") {
		t.Fatal(current, e)
	}
	if e = a.Control("cancel", j.id); e != nil {
		t.Fatal(e)
	}
	partial := filepath.Join(b.State, "incoming", deliveryID(j.Path, j.Hash, j.attempt))
	if _, e = os.Stat(partial); e != nil {
		t.Fatal(e)
	}
	if e = a.Control("retry", j.id); e != nil {
		t.Fatal(e)
	}
	put(t, b.Root, j.Path, "keep this")
	if e = a.Work(); e != nil {
		t.Fatal(e)
	}
	if get(t, b.Root, j.Path) != "keep this" {
		t.Fatal("overwritten destination")
	}
	if e = os.Remove(filepath.Join(b.Root, j.Path)); e != nil {
		t.Fatal(e)
	}
	if e = a.Work(); e != nil {
		t.Fatal(e)
	}
	if get(t, b.Root, j.Path) != content {
		t.Fatal("wrong retry result")
	}
	if _, e = os.Stat(partial); e != nil {
		t.Fatal("lost cancelled attempt", e)
	}
}

func TestDeliveryReplacesOnlyLastVerifiedRevision(t *testing.T) {
	a, b, j, content := transferPair(t)
	if e := a.Work(); e != nil {
		t.Fatal(e)
	}
	for _, next := range []string{"second", "third"} {
		content += next
		put(t, a.Root, j.Path, content)
		if _, e := a.Commit(nil, nil); e != nil {
			t.Fatal(e)
		}
		if next == "third" {
			put(t, b.Root, j.Path, "local edit")
		}
		if e := a.Work(); e != nil {
			t.Fatal(e)
		}
		want := content
		if next == "third" {
			want = "local edit"
		}
		if get(t, b.Root, j.Path) != want {
			t.Fatal("incorrect replacement", next)
		}
	}
}

func TestMetadataAloneDoesNotQueueAndChangedOriginalWaits(t *testing.T) {
	a, b, j, _ := transferPair(t)
	if e := b.Peer("sender", a.Root); e != nil {
		t.Fatal(e)
	}
	if e := b.Transfer(); e != nil {
		t.Fatal(e)
	}
	if ids, e := b.jobIDs(); e != nil || len(ids) != 0 {
		t.Fatal("receiver queued absent payload", ids, e)
	}
	if e := os.Remove(filepath.Join(a.State, "stage", j.Hash)); e != nil {
		t.Fatal(e)
	}
	put(t, a.Root, j.Path, "changed")
	if e := a.Work(); e != nil {
		t.Fatal(e)
	}
	current, e := a.readJob(j.id)
	if e != nil || current.state != "waiting" || !strings.Contains(current.problem, "verification") {
		t.Fatal(current, e)
	}
}

func TestDeliveryRestoresPreviouslyDeliveredHash(t *testing.T) {
	a, b, j, original := transferPair(t)
	if err := a.Work(); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"new bytes", original} {
		put(t, a.Root, j.Path, content)
		if _, err := a.Commit(nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := a.Work(); err != nil {
			t.Fatal(err)
		}
		if got := get(t, b.Root, j.Path); got != content {
			t.Fatal("destination missed transition")
		}
	}
	if err := a.Transfer(); err != nil {
		t.Fatal(err)
	}
	current, err := a.readJob(j.id)
	if err != nil || current.state != "pending" {
		t.Fatal(current.state, err)
	}
	if err := a.Control("cancel", j.id); err != nil {
		t.Fatal(err)
	}
	if err := a.Transfer(); err != nil {
		t.Fatal(err)
	}
	current, err = a.readJob(j.id)
	if err != nil || current.state != "cancelled" {
		t.Fatal(current.state, err)
	}
}

func TestNewPeerWithUnavailableCommittedSource(t *testing.T) {
	a, _, j, _ := transferPair(t)
	if err := os.Remove(filepath.Join(a.State, "stage", j.Hash)); err != nil {
		t.Fatal(err)
	}
	for _, peer := range []string{"changed", "missing"} {
		if peer == "changed" {
			put(t, a.Root, j.Path, "altered")
		} else if err := os.Remove(filepath.Join(a.Root, j.Path)); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), peer)
		if err := a.Peer(peer, target); err != nil {
			t.Fatal(err)
		}
		if err := a.Transfer(); err != nil {
			t.Fatal(err)
		}
		waiting, err := a.readJob(deliveryID(peer, target, j.Path, j.Hash))
		if err != nil || waiting.state != "waiting" || waiting.problem == "" {
			t.Fatal(waiting, err)
		}
	}
}
