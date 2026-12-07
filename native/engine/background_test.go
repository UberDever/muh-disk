package engine

import (
	"context"
	"github.com/UberDever/muh-disk/native/gitstore"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBackgroundSaveWhileBusyAndResumeInOrder(t *testing.T) {
	e := testRepo(t, "queued")
	ctx := t.Context()
	if err := e.lock(ctx); err != nil {
		t.Fatal(err)
	}
	saved := make(chan error, 1)
	go func() {
		for _, action := range []string{"fetch", "commit and receive", "push"} {
			if err := e.QueueWork(WorkRequest{Action: action}); err != nil {
				saved <- err
				return
			}
		}
		saved <- nil
	}()
	select {
	case err := <-saved:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		e.unlock()
		t.Fatal("tap waited for running operation")
	}
	e.unlock()
	scheduledWrite(t, e, "note.md", "hello")
	reopened, err := Open(e.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if len(reopened.view().Requests) != 3 || !reopened.HasBackgroundWork() {
		t.Fatal("queue not saved")
	}
	if err = reopened.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if reopened.HasBackgroundWork() {
		t.Fatal("queue did not drain")
	}
	paths, err := gitstore.Tracked(e.root)
	if err != nil || len(paths) != 1 || paths[0] != "note.md" {
		t.Fatal(paths, err)
	}
}

func TestBackgroundReceiveUsesFetchedCatalog(t *testing.T) {
	receiver, source := retentionPair(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	startServer(t, receiver, ctx)
	startServer(t, source, ctx)
	scheduledWrite(t, source, "photo.jpg", "peer photo")
	retentionCommand(t, source, "repo", "commit")
	scheduledWrite(t, receiver, "local.md", "new note")
	if err := receiver.QueueWork(WorkRequest{Action: "commit and receive"}); err != nil {
		t.Fatal(err)
	}
	if err := receiver.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(filepath.Join(receiver.root, "photo.jpg"))
	if err != nil || string(bytes) != "peer photo" {
		t.Fatal(string(bytes), err)
	}
	jobs := receiver.TransferJobs()
	if len(jobs) != 1 || jobs[0].State != "received" || !jobs[0].Acknowledged {
		t.Fatal(jobs)
	}
	if err := receiver.QueueWork(WorkRequest{Action: "commit and receive"}); err != nil {
		t.Fatal(err)
	}
	if err := receiver.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(receiver.TransferJobs()) != 1 || receiver.HasBackgroundWork() {
		t.Fatal("duplicate pending transfers")
	}
}
