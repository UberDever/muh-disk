package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func expireMetadataBackoff(t *testing.T, e *Engine) {
	t.Helper()
	check(t, e.update(func(s *record) { s.MetadataRetryAt = time.Now().Add(-time.Second) }))
}

func TestMetadataRetryLimitPreservesCommit(t *testing.T) {
	for _, action := range []string{"commit and receive", "push"} {
		t.Run(action, func(t *testing.T) {
			a, b := retentionPair(t)
			t.Run("finish pairing", func(t *testing.T) {
				startServer(t, b, t.Context())
				retentionCommand(t, a, "repo", "sync")
			})
			scheduledWrite(t, a, "note.md", "reviewed")
			var original string
			if action == "push" {
				check(t, gitstore.Stage(a.root, []string{"note.md"}))
				check(t, gitstore.Commit(a.root, "Already committed"))
				var err error
				original, err = gitstore.Head(a.root)
				check(t, err)
			}
			check(t, a.QueueWork(WorkRequest{Action: action}))
			if got := retentionCommand(t, a, "job", "list", "--tag", "metadata"); !strings.Contains(got, "metadata,queued\tMetadata · "+action) {
				t.Fatal(got)
			}
			calls := 0
			ctx := WithTrace(t.Context(), func(msg string) {
				if strings.HasPrefix(msg, "Fetching from ") || (strings.HasPrefix(msg, "Publishing ") && strings.Contains(msg, " to ")) {
					calls++
				}
			})
			for i, delay := range []time.Duration{15 * time.Second, 30 * time.Second} {
				started := time.Now()
				if err := a.Tick(ctx); err == nil || errors.Is(err, ErrSyncCancelled) {
					t.Fatalf("attempt %d: %v", i+1, err)
				}
				s := a.view()
				if s.MetadataFailures != i+1 || s.MetadataRetryAt.Before(started.Add(delay)) || s.MetadataRetryAt.After(time.Now().Add(delay)) {
					t.Fatalf("attempt %d saved %d failures, deadline %v", i+1, s.MetadataFailures, s.MetadataRetryAt)
				}
				if i == 0 {
					scheduledWrite(t, a, "note.md", "later edit")
					check(t, a.Close())
					a = openTestRepo(t, a.root)
					t.Cleanup(func() { a.Close() })
				}
				check(t, a.Tick(ctx))
				listed := retentionCommand(t, a, "job", "list", "--tag", "metadata", "--tag", "failed")
				if !strings.Contains(listed, s.LastError) || !strings.Contains(listed, s.MetadataRetryAt.Local().Format(time.RFC3339)) {
					t.Fatal(listed)
				}
				if calls != i+1 {
					t.Fatalf("contacted peer during backoff: %d calls", calls)
				}
				expireMetadataBackoff(t, a)
			}
			if err := a.Tick(ctx); !errors.Is(err, ErrSyncCancelled) {
				t.Fatalf("third failure: %v", err)
			}
			check(t, a.Tick(ctx))
			if got := retentionCommand(t, a, "job", "list", "--tag", "cancelled"); !strings.Contains(got, "metadata,cancelled,failed") {
				t.Fatal(got)
			}
			if calls != 3 || a.HasBackgroundWork() || !strings.Contains(a.view().LastError, ErrSyncCancelled.Error()) {
				t.Fatalf("worker after cancellation: %d calls, pending=%t, error=%q", calls, a.HasBackgroundWork(), a.view().LastError)
			}
			head, err := gitstore.Head(a.root)
			check(t, err)
			if head == "" || (original != "" && head != original) {
				t.Fatalf("commit after cancellation: %q, original %q", head, original)
			}
			startServer(t, a, t.Context())
			startServer(t, b, t.Context())
			retentionCommand(t, a, "repo", "sync")
			if got := retentionCommand(t, a, "job", "list"); got != "No jobs" {
				t.Fatal(got)
			}
			check(t, b.Tick(t.Context()))
			data, err := os.ReadFile(filepath.Join(b.root, "note.md"))
			check(t, err)
			if string(data) != "reviewed" || a.view().MetadataFailures != 0 {
				t.Fatalf("fresh sync delivered %q with %d failures", data, a.view().MetadataFailures)
			}
		})
	}
}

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

func TestRecordCloneIsolatesPublishedState(t *testing.T) {
	e := testRepo(t, "checkpoint")
	req := WorkRequest{Action: "commit", Deletes: []string{"d"}, Restores: []string{"r"}, Selectors: []string{"s"}}
	if err := e.QueueWork(req); err != nil {
		t.Fatal(err)
	}
	req.Deletes[0], req.Restores[0], req.Selectors[0] = "changed", "changed", "changed"
	if got := e.view().Requests[0]; got.Deletes[0] != "d" || got.Restores[0] != "r" || got.Selectors[0] != "s" {
		t.Fatal("queue retained the caller's mutable request")
	}
	if err := e.update(func(r *record) {
		r.Peers = []content.Peer{{ID: "one"}}
		r.Jobs = []Job{{Path: "path"}}
		r.Sent = map[string]string{"p": "sent"}
		r.Incoming = map[string]content.Tip{"p": {Commit: "incoming"}}
		r.ReviewIncoming = map[string]string{"p": "review"}
		r.Applied = map[string]string{"p": "applied"}
	}); err != nil {
		t.Fatal(err)
	}
	before := e.view()
	saved, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	// Fail the checkpoint after the callback has mutated every reference-bearing field.
	e.statePath = filepath.Join(t.TempDir(), "missing-directory", "state.json")
	if err := e.update(func(next *record) {
		next.Peers[0].ID = "other"
		next.Jobs[0].Path = "other"
		next.Requests[0].Action = "other"
		next.Requests[0].Deletes[0], next.Requests[0].Restores[0], next.Requests[0].Selectors[0] = "x", "y", "z"
		delete(next.Sent, "p")
		delete(next.Incoming, "p")
		delete(next.ReviewIncoming, "p")
		delete(next.Applied, "p")
	}); err == nil {
		t.Fatal("write to missing directory succeeded")
	}
	for _, view := range []record{before, e.view()} {
		unchanged, err := json.Marshal(view)
		if err != nil || !bytes.Equal(saved, unchanged) {
			t.Fatalf("failed writer changed a published view: %s (%v)", unchanged, err)
		}
	}
	empty := record{Peers: []content.Peer{}, Jobs: []Job{}, Requests: []WorkRequest{{Deletes: []string{}, Selectors: []string{}}}, Applied: map[string]string{}, ReviewIncoming: map[string]string{}}
	for _, r := range []record{{}, empty} {
		if !reflect.DeepEqual(r, r.clone()) {
			t.Fatal("clone changed nil or empty collection")
		}
	}
}
