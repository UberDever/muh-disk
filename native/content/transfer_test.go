package content

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

func TestTransferPartialResumesWithoutPermanentlyKeepingMedia(t *testing.T) {
	src := testNode(t, t.TempDir())
	dir := t.TempDir()
	dst := testNode(t, dir)
	peer := servePaired(t, src, dst)
	want := blockPayload(0xab, 0xcd)
	key := cached(t, src, want)
	first, _, resume := interruptProvider(t, src, want)
	for _, job := range []string{"photos/a.jpg", "album/copy.jpg"} {
		if err := dst.WriteTransfer(t.Context(), job, key, io.Discard, []Peer{peer}); err == nil {
			t.Fatal("missing source block should interrupt transfer")
		}
		cache, err := dst.transferCache(job, key)
		check(t, err)
		if _, err := cache.localBlock(first); err != nil {
			t.Fatalf("missing durable progress for %s: %v", job, err)
		}
	}
	if _, err := dst.localBlock(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial leaked into ordinary blocks: %v", err)
	}
	resume()
	reopen := testNode(t, dir)
	for _, job := range []string{"photos/a.jpg", "album/copy.jpg"} {
		var data bytes.Buffer
		if err := reopen.WriteTransfer(t.Context(), job, key, &data, []Peer{peer}); err != nil {
			t.Fatalf("resume %s: %v", job, err)
		}
		if !bytes.Equal(data.Bytes(), want) {
			t.Fatal("resumed different bytes")
		}
		check(t, reopen.StageExpected(t.Context(), key, &data))
		check(t, reopen.DropTransfer(t.Context(), job, key))
		// Once the full-storage ACK arrives, the timed copy owner's staged
		// bytes can actually disappear. The other job can still resume.
		check(t, reopen.DropStage(t.Context(), key))
		if err := reopen.Write(t.Context(), key, io.Discard, nil); err == nil {
			t.Fatal("released bytes still served")
		}
		cache, err := reopen.transferCache(job, key)
		check(t, err)
		if _, err := os.Stat(string(cache)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("job directory not reclaimed: %v", err)
		}
		check(t, reopen.DropTransfer(t.Context(), job, key))
	}
}

func TestDropTransferWaitsForReader(t *testing.T) {
	n := testNode(t, t.TempDir())
	key := cached(t, n, []byte("existing persistent copy"))
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { err := n.WriteTransfer(t.Context(), "a", key, w, nil); w.CloseWithError(err); done <- err }()
	if _, err := io.ReadFull(r, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	wait, stop := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer stop()
	if err := n.DropTransfer(wait, "a", key); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cleaned active reader: %v", err)
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatal(err)
	}
	r.Close()
	check(t, <-done)
	check(t, n.DropTransfer(t.Context(), "a", key))
	localRead(t, n, key, []byte("existing persistent copy"))
}
