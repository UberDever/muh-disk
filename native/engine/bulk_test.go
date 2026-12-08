package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func bulkFiles(t *testing.T, e *Engine, names ...string) {
	t.Helper()
	for _, p := range names {
		scheduledWrite(t, e, p, p)
	}
	retentionCommand(t, e, "repo", "commit")
}

func TestBulkPullPreservesConflictsAndTransfersOtherFiles(t *testing.T) {
	a, b := onlinePair(t)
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
	check(t, os.WriteFile(bad, []byte("my own copy"), 0600))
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
	check(t, err)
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
	check(t, os.Remove(bad))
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
		check(t, os.Remove(filepath.Join(e.root, p)))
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
	check(t, e.Close())
	reopened := openTestRepo(t, e.root)
	t.Cleanup(func() { reopened.Close() })
	check(t, reopened.Tick(t.Context()))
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
		check(t, os.Remove(filepath.Join(e.root, name)))
	}
	first, err := e.queuePull(t.Context(), nil, nil)
	check(t, err)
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
	e.activeJobs[old.Path] = &transferAttempt{cancel: cancel}
	e.activeJobs["b.jpg"] = &transferAttempt{cancel: stopPause}
	e.mu.Unlock()
	if _, err = e.queuePull(t.Context(), nil, nil); err != nil {
		t.Fatal(err)
	}
	s := e.view()
	if ongoing.Err() != nil || s.Jobs[0].State != "transferring" || s.Jobs[1].State != "queued" || s.Jobs[2].State != "queued" || pausing.Err() == nil {
		t.Fatalf("active/resume state: %+v", s.Jobs)
	}

	scheduledWrite(t, e, old.Path, "new version")
	retentionCommand(t, e, "repo", "commit")
	check(t, os.Remove(filepath.Join(e.root, old.Path)))
	batch, err := e.queuePull(t.Context(), nil, nil)
	check(t, err)
	now := batch.blobs[0]
	persisted, err := readRecord(e.statePath)
	check(t, err)
	if old.CID == now.CID || ongoing.Err() == nil || persisted.Jobs[0].CID != now.CID || persisted.Jobs[0].State != "queued" {
		t.Fatalf("replacement lost: %+v %+v", old, persisted.Jobs)
	}
	e.mu.Lock()
	delete(e.activeJobs, old.Path)
	delete(e.activeJobs, "b.jpg")
	e.mu.Unlock()
	if _, ack, err := e.deliver(t.Context(), old.Path, old.CID, nil, nil); err != nil || ack != nil {
		t.Fatalf("superseded attempt did work: %v %v", ack, err)
	}
	if changed := e.view().Jobs; !reflect.DeepEqual(changed, persisted.Jobs) {
		t.Fatalf("stale caller modified newer jobs: %+v", changed)
	}
	check(t, e.Tick(t.Context()))
	jobs := e.view().Jobs
	if slices.ContainsFunc(jobs, func(j Job) bool { return j.State != "received" }) || jobs[0].CID != now.CID {
		t.Fatalf("new selection did not finish: %+v", jobs)
	}
}

func TestBulkCountsAFileCreatedBeforeACKFailure(t *testing.T) {
	source, receiver := onlinePair(t)
	bulkFiles(t, source, "new.jpg")
	retentionCommand(t, receiver, "repo", "sync")
	dir := filepath.Join(receiver.root, ".muh-disk", "receipts")
	check(t, os.WriteFile(dir, []byte("blocked"), 0600))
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

func TestSynchronousPullSharesDaemonDeliveryResults(t *testing.T) {
	source, receiver := onlinePair(t)
	bulkFiles(t, source, "a.jpg", "b.jpg", "c.jpg")
	retentionCommand(t, receiver, "repo", "sync")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	type reply struct {
		text string
		err  error
	}
	launch := func(ctx context.Context, selectors ...string) <-chan reply {
		result := make(chan reply, 1)
		go func() {
			text, err := receiver.Do(ctx, append([]string{"blob", "pull"}, selectors...)...)
			result <- reply{text, err}
		}()
		return result
	}
	// The first foreground command is still receiving a.jpg when Tick takes b.jpg.
	hold := func(path string) (context.Context, <-chan struct{}, func()) {
		started, release := make(chan struct{}), make(chan struct{})
		return WithTrace(ctx, func(line string) {
			if strings.HasPrefix(line, "Receiving "+path+" ·") {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		}), started, func() { close(release) }
	}
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	firstCtx, firstStarted, finishFirst := hold("a.jpg")
	first := launch(firstCtx, "*.jpg")
	wait(firstStarted)
	workerCtx, workerStarted, finishWorker := hold("b.jpg")
	worker := make(chan error, 1)
	go func() { worker <- receiver.Tick(workerCtx) }()
	wait(workerStarted)

	// A second batch joins b.jpg while its writer is still running. A separate
	// bulk pull can leave the same attempt without cancelling that writer.
	join := func(parent context.Context, selector string) <-chan reply {
		selected := make(chan struct{})
		result := launch(WithTrace(parent, func(line string) {
			if strings.HasPrefix(line, "Queued ") || strings.HasPrefix(line, "Transfer already in progress") {
				close(selected)
			}
		}), selector)
		wait(selected)
		return result
	}
	second := join(ctx, "b*.jpg")
	leaving, leave := context.WithCancel(ctx)
	cancelled := join(leaving, "b*.jpg")
	leave()
	if got := <-cancelled; !errors.Is(got.err, context.Canceled) {
		t.Fatalf("cancelled waiter: %+v", got)
	}
	if _, err := receiver.Do(ctx, "blob", "pull", "b.jpg"); err == nil || err.Error() != "transfer already in progress" {
		t.Fatalf("already-active named transfer: %v", err)
	}
	finishWorker()
	check(t, <-worker)
	if got := <-second; got.err != nil || got.text != "Created 1 locally. Skipped 0 existing." {
		t.Fatalf("overlapping pull: %+v", got)
	}
	finishFirst()
	if got := <-first; got.err != nil || got.text != "Created 3 locally. Skipped 0 existing." {
		t.Fatalf("initial pull: %+v", got)
	}
	if got := retentionCommand(t, receiver, "blob", "pull"); got != "Created 0 locally. Skipped 3 existing." {
		t.Fatal(got)
	}
	if len(receiver.TransferJobs()) != 3 || len(receiver.pulls) != 0 || len(receiver.activeJobs) != 0 {
		t.Fatal("transfer or batch ownership survived completion")
	}
}
