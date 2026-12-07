package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func bulkFiles(t *testing.T, e *Engine, names ...string) {
	t.Helper()
	for _, p := range names {
		file := filepath.Join(e.root, p)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(p), 0600); err != nil {
			t.Fatal(err)
		}
	}
	retentionCommand(t, e, "repo", "commit")
}

func TestBulkPullPreservesConflictsAndTransfersOtherFiles(t *testing.T) {
	a, b := retentionPair(t)
	startServer(t, a, t.Context())
	startServer(t, b, t.Context())
	names := []string{"a.jpg", "album/b.jpg", "album/nested/c.jpg", "album/track.ogg"}
	bulkFiles(t, a, names...)
	retentionCommand(t, b, "repo", "sync")
	if len(b.view().Jobs) != 0 {
		t.Fatal("metadata sync started transfers")
	}
	if _, err := b.Do(t.Context(), "blob", "pull", "a.jpg", "missing*.png"); err == nil || len(b.view().Jobs) != 0 {
		t.Fatalf("invalid selector registered a partial request: %v", err)
	}
	bad := filepath.Join(b.root, "a.jpg")
	if err := os.WriteFile(bad, []byte("my own copy"), 0600); err != nil {
		t.Fatal(err)
	}
	// A named pull can verify an occupied destination; bulk receive skips it
	// without replacing the file or changing an existing transfer job.
	if _, err := b.Do(t.Context(), "blob", "pull", "a.jpg"); err == nil || !strings.Contains(err.Error(), "a.jpg") {
		t.Fatalf("expected occupied path: %v", err)
	}
	result, err := b.Do(t.Context(), "blob", "pull", "*.jpg", "album/track.ogg", "album/b.jpg")
	if err != nil || result != "Created 3 locally. Skipped 1 existing." {
		t.Fatalf("mixed result %q %v", result, err)
	}
	state, err := readRecord(b.statePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Jobs) != len(names) {
		t.Fatalf("incomplete persisted batch: %+v", state.Jobs)
	}
	for i, p := range names {
		j := state.Jobs[i]
		if j.Path != p {
			t.Fatalf("unstable job order: %+v", state.Jobs)
		}
		want := []byte(p)
		if i == 0 {
			want = []byte("my own copy")
			if j.State != "waiting" || j.Error == "" {
				t.Fatalf("unreported conflict: %+v", j)
			}
		} else if j.State != "received" || !j.Acknowledged {
			t.Fatalf("delivery or ACK missing: %+v", j)
		}
		got, err := os.ReadFile(filepath.Join(b.root, p))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("file %q: %q, %v", p, got, err)
		}
	}
	if err = os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	if out := retentionCommand(t, b, "job", "retry", "a.jpg"); !strings.Contains(out, "Received a.jpg. Delivery ACK recorded.") {
		t.Fatal(out)
	}
	out := retentionCommand(t, b, "blob", "pull")
	if out != "Created 0 locally. Skipped 4 existing." {
		t.Fatal(out)
	}
}

func TestBulkQueueSurvivesRestartBeforeFirstTransfer(t *testing.T) {
	e := testRepo(t, "restart")
	if out, err := e.Do(t.Context(), "blob", "pull"); err != nil || !strings.Contains(out, "No committed blobs") {
		t.Fatalf("empty repo: %q %v", out, err)
	}
	names := []string{"alpha.jpg", "nested/beta.jpg"}
	bulkFiles(t, e, names...)
	for _, p := range names {
		if err := os.Remove(filepath.Join(e.root, p)); err != nil {
			t.Fatal(err)
		}
	}
	queued, err := e.QueuePull(t.Context(), "*.jpg")
	if err != nil || !strings.Contains(queued, "2 blobs") {
		t.Fatalf("queue: %q %v", queued, err)
	}
	for _, p := range names {
		if _, err := os.Stat(filepath.Join(e.root, p)); !os.IsNotExist(err) {
			t.Fatalf("enqueue-only wrote %s: %v", p, err)
		}
	}
	if _, err = e.QueueJob(t.Context(), "pause", names[0]); err != nil {
		t.Fatal(err)
	}
	if _, err = e.QueueJob(t.Context(), "resume", names[0]); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(e.root, names[0])); !os.IsNotExist(err) {
		t.Fatalf("resume waited for transfer: %v", err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(e.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	if err = reopened.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, p := range names {
		got, err := os.ReadFile(filepath.Join(reopened.root, p))
		if err != nil || string(got) != p {
			t.Fatalf("restarted delivery %s: %q, %v", p, got, err)
		}
		jobs := reopened.view().Jobs
		j := jobs[jobIndex(jobs, p)]
		if j.State != "received" || !j.Acknowledged {
			t.Fatalf("missing receipt after restart: %+v", j)
		}
	}
}

func TestBulkQueueRespectsActiveVersionsAndExplicitResume(t *testing.T) {
	e := testRepo(t, "versions")
	names := []string{"a.jpg", "b.jpg", "c.jpg"}
	bulkFiles(t, e, names...)
	for _, name := range names {
		if err := os.Remove(filepath.Join(e.root, name)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := e.queuePull(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	old := first.blobs[0]
	if err = e.update(func(s *record) {
		s.Jobs[0].State = "transferring"
		s.Jobs[1].State = "paused"
		s.Jobs[2].State = "cancelled"
	}); err != nil {
		t.Fatal(err)
	}
	ongoing, cancel := context.WithCancel(t.Context())
	defer cancel()
	pausing, stopPause := context.WithCancel(t.Context())
	defer stopPause()
	e.mu.Lock()
	e.cancelJobs[old.Path] = cancel
	e.cancelJobs["b.jpg"] = stopPause
	e.mu.Unlock()
	if _, err = e.queuePull(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	s := e.view()
	if ongoing.Err() != nil || s.Jobs[0].State != "transferring" || s.Jobs[1].State != "queued" || s.Jobs[2].State != "queued" || pausing.Err() == nil {
		t.Fatalf("active/resume state: %+v", s.Jobs)
	}

	if err = os.WriteFile(filepath.Join(e.root, old.Path), []byte("new version"), 0600); err != nil {
		t.Fatal(err)
	}
	retentionCommand(t, e, "repo", "commit")
	if err := os.Remove(filepath.Join(e.root, old.Path)); err != nil {
		t.Fatal(err)
	}
	batch, err := e.queuePull(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := batch.blobs[0]
	persisted, err := readRecord(e.statePath)
	if err != nil {
		t.Fatal(err)
	}
	if old.CID == now.CID || ongoing.Err() == nil || persisted.Jobs[0].CID != now.CID || persisted.Jobs[0].State != "queued" {
		t.Fatalf("replacement lost: %+v %+v", old, persisted.Jobs)
	}
	e.mu.Lock()
	delete(e.cancelJobs, old.Path)
	delete(e.cancelJobs, "b.jpg")
	e.mu.Unlock()
	if ack, err := e.deliverVersion(t.Context(), old.Path, old.CID); err != nil || ack != nil {
		t.Fatalf("superseded attempt did work: %v %v", ack, err)
	}
	if changed := e.view().Jobs; !reflect.DeepEqual(changed, persisted.Jobs) {
		t.Fatalf("stale caller modified newer jobs: %+v", changed)
	}
	if err = e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	jobs := e.view().Jobs
	if slices.ContainsFunc(jobs, func(j Job) bool { return j.State != "received" }) || jobs[0].CID != now.CID {
		t.Fatalf("new selection did not finish: %+v", jobs)
	}
}

func TestBulkCountsAFileCreatedBeforeACKFailure(t *testing.T) {
	source, receiver := retentionPair(t)
	startServer(t, source, t.Context())
	startServer(t, receiver, t.Context())
	bulkFiles(t, source, "new.jpg")
	retentionCommand(t, receiver, "repo", "sync")
	dir := filepath.Join(receiver.root, ".muh-disk", "receipts")
	if err := os.WriteFile(dir, []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := receiver.Do(t.Context(), "blob", "pull")
	if err == nil || !strings.Contains(out, "Created 1 locally. Skipped 0 existing. 1 unfinished.") {
		t.Fatalf("%q %v", out, err)
	}
	data, err := os.ReadFile(filepath.Join(receiver.root, "new.jpg"))
	if err != nil || string(data) != "new.jpg" {
		t.Fatal(string(data), err)
	}
	repeat, err := receiver.Do(t.Context(), "blob", "pull")
	if err != nil || repeat != "Created 0 locally. Skipped 1 existing." {
		t.Fatal(repeat, err)
	}
	if got := receiver.TransferJobs(); len(got) != 1 || got[0].State != "waiting" {
		t.Fatal(got)
	}
}
