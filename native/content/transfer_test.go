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
	peer := serveNode(t, src, Hooks{Allow: func(id string) bool { return id == dst.ID() }, Head: func(context.Context) (Tip, error) { return Tip{}, nil }, Announce: noopAnnounce})
	a := bytes.Repeat([]byte{0xab}, chunkSize)
	b := bytes.Repeat([]byte{0xcd}, chunkSize)
	want := append(bytes.Clone(a), b...)
	key := cached(t, src, want)
	first, last := rawCID(t, a), rawCID(t, b)
	if err := os.Remove(src.blockPath(last)); err != nil {
		t.Fatal(err)
	}
	for _, job := range []string{"photos/a.jpg", "album/copy.jpg"} {
		if err := dst.WriteTransfer(t.Context(), job, key, io.Discard, []Peer{peer}); err == nil {
			t.Fatal("missing source block should interrupt transfer")
		}
		cache, err := dst.transferCache(job, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cache.localBlock(first); err != nil {
			t.Fatalf("missing durable progress for %s: %v", job, err)
		}
	}
	if _, err := dst.localBlock(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial leaked into ordinary blocks: %v", err)
	}
	if err := src.keepBlock(last, b); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src.blockPath(first)); err != nil {
		t.Fatal(err)
	}
	reopen := testNode(t, dir)
	for _, job := range []string{"photos/a.jpg", "album/copy.jpg"} {
		var data bytes.Buffer
		if err := reopen.WriteTransfer(t.Context(), job, key, &data, []Peer{peer}); err != nil {
			t.Fatalf("resume %s: %v", job, err)
		}
		if !bytes.Equal(data.Bytes(), want) {
			t.Fatal("resumed different bytes")
		}
		if err := reopen.StageExpected(t.Context(), key, &data); err != nil {
			t.Fatal(err)
		}
		if err := reopen.DropTransfer(t.Context(), job, key); err != nil {
			t.Fatal(err)
		}
		// Once the full-storage ACK arrives, the timed copy owner's staged
		// bytes can actually disappear. The other job can still resume.
		if err := reopen.DropStage(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		if err := reopen.Write(t.Context(), key, io.Discard, nil); err == nil {
			t.Fatal("released bytes still served")
		}
		cache, err := reopen.transferCache(job, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(string(cache)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("job directory not reclaimed: %v", err)
		}
		if err := reopen.DropTransfer(t.Context(), job, key); err != nil {
			t.Fatal(err)
		}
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
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := n.DropTransfer(t.Context(), "a", key); err != nil {
		t.Fatal(err)
	}
	localRead(t, n, key, []byte("existing persistent copy"))
}
