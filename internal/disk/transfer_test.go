package disk

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func transferPair(t *testing.T) (*Repo, *Repo, delivery, string) {
	t.Helper()
	a, b := repoPair(t, sandbox(t))
	if e := a.Peer("b", b.Root); e != nil {
		t.Fatal(e)
	}
	content := strings.Repeat("1234567890", transferChunk/5)
	put(t, a.Root, "media/disk.jpg", content)
	commitTest(t, a)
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
	n, done, e := exchange(t.Context(), j, "chunk", []byte(content[:transferChunk]))
	if e != nil || done || n != transferChunk {
		t.Fatal(n, done, e)
	}
	state, e := b.Status()
	if e != nil || !strings.Contains(state, "in-progress "+number(n)+"/"+number(j.Size)+" bytes") {
		t.Fatalf("receiver progress: %s %v", state, e)
	}
	if _, _, e = exchange(t.Context(), j, "chunk", []byte("duplicate")); e == nil {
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
	if e != nil || current.state != "complete" || current.offset != j.Size || current.attempt == j.attempt {
		t.Fatal(current, e)
	}
}
func TestCorruptDeliveryRetry(t *testing.T) {
	a, b, j, content := transferPair(t)
	bad := []byte(content[:transferChunk])
	bad[0] ^= 1
	if _, _, e := exchange(t.Context(), j, "chunk", bad); e != nil {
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
		commitTest(t, a)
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
		commitTest(t, a)
		if err := a.Work(); err != nil {
			t.Fatal(err)
		}
		if got := get(t, b.Root, j.Path); got != content {
			t.Fatal("destination missed transition")
		}
	}
	restored, err := a.readJob(j.id)
	if err != nil || restored.attempt == j.attempt {
		t.Fatalf("returning to an earlier revision needs a fresh attempt: %v, %v", restored, err)
	}
	receipt := filepath.Join(b.State, "incoming", deliveryID(j.Path, j.Hash, restored.attempt)+".info")
	first, err := os.Stat(receipt)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if i == 1 {
			// A previous version could report a matching worktree complete while
			// retaining stale bytes from an earlier interrupted attempt.
			if err := os.WriteFile(strings.TrimSuffix(receipt, ".info"), []byte("stale partial"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(b.Root, j.Path)); err != nil {
				t.Fatal(err)
			}
		}
		if err := a.Transfer(); err != nil {
			t.Fatal(err)
		}
		if err := a.Work(); err != nil {
			t.Fatal(err)
		}
		got, err := a.readJob(j.id)
		if err != nil || got.attempt != restored.attempt || got.state != "complete" || get(t, b.Root, j.Path) != original {
			t.Fatalf("reverification failed: %v, %v", got, err)
		}
		if i == 0 {
			same, err := os.Stat(receipt)
			if err != nil || !os.SameFile(first, same) {
				t.Fatalf("reverification rewrote the receipt: %v", err)
			}
		}
		status, err := b.Status()
		if err != nil || strings.Count(status, "Incoming ") != 3 {
			t.Fatalf("unchanged revision created another incoming receipt: %v, %s", err, status)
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

func TestReverifyResetsStaleReceiverPrefix(t *testing.T) {
	a, b, j, payload := transferPair(t)
	check(t, a.Work())
	partial := filepath.Join(b.State, "incoming", deliveryID(j.Path, j.Hash, j.attempt))
	// An older peer can return its stale offset even for a completed attempt.
	check(t, os.Remove(filepath.Join(b.Root, j.Path)))
	check(t, os.Remove(partial+".info"))
	check(t, os.WriteFile(partial, []byte("damaged prefix"), 0600))
	check(t, a.Transfer())
	check(t, a.Work())
	got, err := a.readJob(j.id)
	check(t, err)
	if got.state != "complete" || got.attempt == j.attempt || get(t, b.Root, j.Path) != payload {
		t.Fatalf("repair failed: %s (%s)", got.state, got.problem)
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

func TestDaemonShutdownInterruptsSSH(t *testing.T) {
	a, _, j, _ := transferPair(t)
	j.target = "testhost:/receiver"
	if err := a.saveJob(j); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	t.Setenv("TRANSFER_STARTED", started)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\ntouch \"$TRANSFER_STARTED\"\nexec sleep 10\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Daemon(ctx, io.Discard, time.Minute) }()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("worker never reached the transport")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown left the SSH transfer running")
	}
	saved, err := a.readJob(j.id)
	if err != nil || saved != j {
		t.Fatalf("shutdown changed the interrupted attempt: %v, %v", saved, err)
	}
}

func TestDeliveryCancellationWhileReceiverIsLocked(t *testing.T) {
	a, b, j, content := transferPair(t)
	release, err := lock(b.State, "metadata.lock", true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.work(ctx) }()
	select {
	case err = <-done:
		release()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cancelled receiver: %v", err)
		}
	case <-time.After(2 * time.Second):
		release()
		<-done
		t.Fatal("stopped worker waited for the receiver lock")
	}
	if err := a.Work(); err != nil || get(t, b.Root, j.Path) != content {
		t.Fatalf("resume: %v", err)
	}
}
