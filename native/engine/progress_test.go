package engine

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/content"
)

func TestTransferJobsWhilePeerIsSending(t *testing.T) {
	src, dst := testRepo(t, "provider"), testRepo(t, "receiver")
	data := append(bytes.Repeat([]byte{3}, 256<<10), bytes.Repeat([]byte{4}, 256<<10)...)
	key, err := src.node.Add(t.Context(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var waiting sync.Once
	blocked := make(chan struct{})
	server := make(chan error, 1)
	go func() {
		server <- src.node.Serve(ctx, listener, content.Hooks{
			Allow: func(id string) bool {
				// Hold the peer once the receiver has assembled the first block.
				jobs := dst.TransferJobs()
				if len(jobs) == 1 && jobs[0].ReceivedBytes == 256<<10 {
					waiting.Do(func() { close(blocked) })
					<-ctx.Done()
				}
				return id == dst.node.ID()
			},
			Head:     func(context.Context) (content.Tip, error) { return content.Tip{}, nil },
			Announce: func(context.Context, string, content.Tip) error { return nil },
		})
	}()
	defer func() {
		cancel()
		if err := <-server; err != nil {
			t.Error(err)
		}
	}()

	const name = "photo.jpg"
	if err := dst.update(func(s *record) {
		s.Peers = []content.Peer{{ID: src.node.ID(), Address: listener.Addr().String()}}
		s.Jobs = []Job{{Path: name, CID: key, Size: int64(len(data)), State: "queued"}}
	}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		ack, err := dst.deliver(ctx, name)
		if ack != nil && err == nil {
			err = errors.New("paused transfer completed")
		}
		done <- err
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("peer never requested the final block")
	}
	for {
		j := dst.TransferJobs()[0]
		if j.State != "transferring" || j.ACKKnown || j.Acknowledged {
			t.Fatalf("premature completion: %+v", j)
		}
		if j.TransferPhase == "receiving" && j.ReceivedBytes == 256<<10 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("missing live byte count: %+v", j)
		case <-time.After(time.Millisecond * 5):
		}
	}
	if _, err := os.Stat(filepath.Join(dst.root, name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial published: %v", err)
	}
	if _, err := dst.QueueJob(ctx, "pause", name); err != nil {
		t.Fatal(err)
	}
	j := dst.TransferJobs()[0]
	if j.State != "paused" || j.ReceivedBytes != 0 || j.TransferPhase != "" || j.Acknowledged {
		t.Fatalf("paused job exposes stale progress: %+v", j)
	}
}
