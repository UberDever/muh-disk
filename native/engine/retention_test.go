package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
)

func retentionCommand(t *testing.T, e *Engine, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return testCommand(t, ctx, e, args...)
}

func retentionPair(t *testing.T) (*Engine, *Engine) {
	t.Helper()
	a, b := testRepo(t, "laptop"), testRepo(t, "pixel")
	for _, pair := range [][2]*Engine{{a, b}, {b, a}} {
		other := pair[1]
		retentionCommand(t, pair[0], "peer", "pair", fmt.Sprintf("127.0.0.1:%d#%s", other.view().Port, other.node.ID()))
	}
	return a, b
}

func maintenanceAt(t *testing.T, e *Engine, now time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.lock(ctx); err != nil {
		t.Fatal(err)
	}
	defer e.unlock()
	if err := e.maintenance(ctx, now); err != nil {
		t.Fatal(err)
	}
}

func retained(t *testing.T, e *Engine, cid string, want bool) {
	t.Helper()
	got, err := e.node.HasStage(cid)
	if err != nil || got != want {
		t.Fatalf("stage %s present = %t, want %t (%v)", cid, got, want, err)
	}
}

func original(t *testing.T, e *Engine, name string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(e.root, name))
	if want == nil {
		if !os.IsNotExist(err) {
			t.Fatalf("expected %s to be absent in %s, got %v", name, e.root, err)
		}
		return
	}
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("contents of %s in %s differ (%v)", name, e.root, err)
	}
}

func sourceMedia(t *testing.T, e *Engine, name string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.root, name), data, 0600); err != nil {
		t.Fatal(err)
	}
	cid, err := content.Hash(context.Background(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return cid
}

// Persist an offline commit request, close the source and expire its
// materialized file before Git can create the commit. Only the retained stage
// can serve these bytes after reconnecting.
func TestOriginalExpiresOfflineBeforeGitCommitAndRemainsDeliverable(t *testing.T) {
	a, b := retentionPair(t)
	retentionCommand(t, a, "repo", "rules", "--original-ttl", "12h")
	const name = "offline.jpg"
	data := bytes.Repeat([]byte("retained offline\n"), 32000)
	cid := sourceMedia(t, a, name, data)
	if _, err := a.Do(context.Background(), "repo", "commit"); err == nil || !a.view().Commit {
		t.Fatal("paired offline source should queue the metadata commit")
	}
	retained(t, a, cid, true)
	// Restart a real engine handle to load the persisted timer and stage.
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a, err = Open(a.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	if got := retentionCommand(t, a, "blob", "list"); strings.Contains(got, name) {
		t.Fatalf("staging leaked into committed registry: %s", got)
	}
	maintenanceAt(t, a, time.Now().Add(time.Hour))
	original(t, a, name, data)
	maintenanceAt(t, a, time.Now().Add(13*time.Hour))
	original(t, a, name, nil)
	retained(t, a, cid, true)
	if out := retentionCommand(t, a, "repo", "review"); strings.Contains(out, name) {
		t.Fatalf("expiry suggested a tracked deletion: %s", out)
	}
	if out := retentionCommand(t, a, "repo", "status"); !strings.Contains(out, "by TTL: "+name) {
		t.Fatalf("status omitted local expiry reason: %s", out)
	}
	startServer(t, a, context.Background())
	startServer(t, b, context.Background())
	expireMetadataBackoff(t, a)
	if err := a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	retentionCommand(t, b, "repo", "sync")
	if out := retentionCommand(t, b, "blob", "list"); !strings.Contains(out, cid) {
		t.Fatalf("Git pointer missing after source expiry: %s", out)
	}
	original(t, b, name, nil)
	retentionCommand(t, b, "blob", "pull", name)
	original(t, b, name, data)
	// A receipt on the destination has yet to reach source metadata.
	maintenanceAt(t, a, time.Now().Add(24*time.Hour))
	retained(t, a, cid, true)
	retentionCommand(t, b, "repo", "push")
	retentionCommand(t, a, "repo", "fetch")
	maintenanceAt(t, a, time.Now().Add(24*time.Hour))
	retained(t, a, cid, false)
	original(t, b, name, data)

}

func TestReceiverACKReleasesStageIndependentlyOfOriginalTTL(t *testing.T) {
	for _, rule := range []string{"7d", "off"} {
		t.Run(rule, func(t *testing.T) {
			a, b := retentionPair(t)
			startServer(t, a, context.Background())
			startServer(t, b, context.Background())
			retentionCommand(t, a, "repo", "rules", "--original-ttl", rule)
			retentionCommand(t, b, "repo", "rules", "--original-ttl", "7d")
			const name = "same-bytes.jpg"
			data := []byte("existing photo copy")
			cid := sourceMedia(t, a, name, data)
			retentionCommand(t, a, "repo", "commit")
			retentionCommand(t, b, "repo", "sync")
			// A user can explicitly accept a matching existing file. Repeated
			// pulls produce a single receipt and cannot free an unrelated CID.
			sourceMedia(t, b, name, data)
			retentionCommand(t, b, "blob", "pull", name)
			if s, err := b.Snapshot(); err != nil || len(s.Receipts) != 0 {
				t.Fatalf("TTL-enabled receiver acknowledged existing bytes: %+v (%v)", s.Receipts, err)
			}
			retentionCommand(t, b, "repo", "rules", "--original-ttl", "full")
			for i := 0; i < 2; i++ {
				if out := retentionCommand(t, b, "blob", "pull", name); !strings.Contains(out, "Delivery ACK recorded") {
					t.Fatalf("full-retention pull: %s", out)
				}
			}
			maintenanceAt(t, a, time.Now().Add(time.Hour))
			retained(t, a, cid, true)
			retentionCommand(t, b, "repo", "push")
			retentionCommand(t, a, "repo", "fetch")
			maintenanceAt(t, a, time.Now().Add(time.Hour))
			retained(t, a, cid, false)
			original(t, a, name, data)
			if out := retentionCommand(t, a, "repo", "status"); strings.Contains(strings.ToLower(out), "stage released") {
				t.Fatalf("release appeared in repo status: %s", out)
			}
			if out := retentionCommand(t, a, "stage", "list", "--all", "--filter", name); !strings.Contains(out, "released after ACK\t"+name+"\t"+cid) {
				t.Fatalf("release missing from stage history: %s", out)
			}
			stats, err := a.Snapshot()
			if err != nil || len(stats.Receipts) != 1 || stats.Receipts[0].Device != b.node.ID() || stats.Receipts[0].CID != cid {
				t.Fatalf("unexpected receipts %+v (%v)", stats.Receipts, err)
			}
			maintenanceAt(t, a, time.Now().Add(8*24*time.Hour))
			if rule == "off" {
				original(t, a, name, data)
			} else {
				original(t, a, name, nil)
			}
			retentionCommand(t, b, "repo", "commit")
			maintenanceAt(t, b, time.Now().Add(8*24*time.Hour))
			original(t, b, name, data)
			// A receipt is already in Git. Today's temporary retry still
			// reports what this attempt did under the new policy.
			retentionCommand(t, b, "repo", "rules", "--original-ttl", "7d")
			if out := retentionCommand(t, b, "job", "retry", name); !strings.Contains(out, "No ACK issued by this download") {
				t.Fatalf("temporary retry: %s", out)
			}
			want := "completed,no-ack\t" + name
			if out := retentionCommand(t, b, "job", "list", "--all"); !strings.HasPrefix(out, want) {
				t.Fatalf("job list conflated historical receipt with latest attempt: %s", out)
			}
		})
	}
}

func TestOldACKCannotReleaseStageForNewRevision(t *testing.T) {
	a, b := retentionPair(t)
	startServer(t, a, context.Background())
	startServer(t, b, context.Background())
	const name = "replace.jpg"
	old := sourceMedia(t, a, name, []byte("first photo"))
	retentionCommand(t, a, "repo", "commit")
	retentionCommand(t, b, "repo", "sync")
	retentionCommand(t, b, "blob", "pull", name)
	retentionCommand(t, b, "repo", "push")
	retentionCommand(t, a, "repo", "fetch")
	maintenanceAt(t, a, time.Now())
	retained(t, a, old, false)
	updated := []byte("a different revision")
	next := sourceMedia(t, a, name, updated)
	retentionCommand(t, a, "repo", "commit")
	maintenanceAt(t, a, time.Now().Add(24*time.Hour))
	retained(t, a, next, true)
	original(t, a, name, updated)
}

func TestExpiredStageCannotRemoveEditedWorktreeFile(t *testing.T) {
	a, _ := retentionPair(t)
	retentionCommand(t, a, "repo", "rules", "--original-ttl", "12h")
	const name = "edited.jpg"
	old := sourceMedia(t, a, name, []byte("first"))
	if _, err := a.Do(context.Background(), "repo", "commit"); err == nil || !a.view().Commit {
		t.Fatal("expected an offline commit request")
	}
	edited := []byte("later uncommitted version")
	sourceMedia(t, a, name, edited)
	maintenanceAt(t, a, time.Now().Add(13*time.Hour))
	original(t, a, name, edited)
	retained(t, a, old, true)
}

func TestSharedStageNeedsReceiptForEachPath(t *testing.T) {
	a, b := retentionPair(t)
	startServer(t, a, context.Background())
	startServer(t, b, context.Background())
	data := []byte("photo copied into two album paths")
	cid := sourceMedia(t, a, "one.jpg", data)
	sourceMedia(t, a, "two.jpg", data)
	retentionCommand(t, a, "repo", "commit")
	retentionCommand(t, b, "repo", "sync")
	for _, name := range []string{"one.jpg", "two.jpg"} {
		retentionCommand(t, b, "blob", "pull", name)
		retentionCommand(t, b, "repo", "push")
		retentionCommand(t, a, "repo", "fetch")
		maintenanceAt(t, a, time.Now())
		retained(t, a, cid, name == "one.jpg")
	}
}

// Each mobile device originates one file, fetches the other over its peer
// connection, then retries an already-matching destination. Only the storage
// peer's later verified downloads may acknowledge either stage.
func TestMobileStagesWaitForFullRetentionStoragePeer(t *testing.T) {
	phone, laptop, storage := testRepo(t, "phone"), testRepo(t, "laptop"), testRepo(t, "storage")
	mobile := []*Engine{phone, laptop}
	names := []string{"phone.jpg", "laptop.jpg"}
	data := [][]byte{bytes.Repeat([]byte("phone image"), 32000), bytes.Repeat([]byte("laptop image"), 33000)}
	cids := make([]string, 2)
	for _, e := range []*Engine{phone, laptop, storage} {
		startServer(t, e, context.Background())
	}
	for i, e := range mobile {
		retentionCommand(t, e, "repo", "rules", "--original-ttl", "7d")
		cids[i] = sourceMedia(t, e, names[i], data[i])
		retentionCommand(t, e, "repo", "commit")
		retained(t, e, cids[i], true)
	}
	retentionCommand(t, storage, "repo", "rules", "--original-ttl", "full")
	for _, pair := range [][2]*Engine{{phone, laptop}, {phone, storage}, {laptop, storage}} {
		for _, direction := range [][2]*Engine{pair, {pair[1], pair[0]}} {
			remote := direction[1]
			retentionCommand(t, direction[0], "peer", "pair", fmt.Sprintf("127.0.0.1:%d#%s", remote.view().Port, remote.node.ID()))
		}
	}
	for i, e := range mobile {
		other := 1 - i
		retentionCommand(t, e, "repo", "sync")
		original(t, e, names[other], nil)
		for j := 0; j < 2; j++ {
			retentionCommand(t, e, "blob", "pull", names[other])
		}
		original(t, e, names[other], data[other])
		s, err := e.Snapshot()
		if err != nil || len(s.Receipts) != 0 || len(s.Jobs) != 1 || s.Jobs[0].State != "received" {
			t.Fatalf("mobile should complete the transfer without a receipt: %+v, %v", s, err)
		}
		retentionCommand(t, e, "repo", "push")
	}
	for _, e := range mobile {
		retentionCommand(t, e, "repo", "fetch")
		maintenanceAt(t, e, time.Now().Add(8*24*time.Hour))
		for i, cid := range cids {
			retained(t, e, cid, true)
			original(t, e, names[i], nil)
		}
	}
	retentionCommand(t, storage, "repo", "sync")
	s, err := storage.Snapshot()
	if err != nil || len(s.Receipts) != 0 {
		t.Fatalf("no receipt should have circulated: %+v (%v)", s.Receipts, err)
	}
	for i, name := range names {
		retentionCommand(t, storage, "blob", "pull", name)
		original(t, storage, name, data[i])
	}
	// The receipt remains local until explicitly published.
	for i, e := range mobile {
		maintenanceAt(t, e, time.Now())
		retained(t, e, cids[i], true)
	}
	retentionCommand(t, storage, "repo", "push")
	for _, e := range mobile {
		retentionCommand(t, e, "repo", "fetch")
		s, err := e.Snapshot()
		if err != nil || len(s.Receipts) != 2 {
			t.Fatalf("expected a storage receipt per file: %+v (%v)", s.Receipts, err)
		}
		for _, r := range s.Receipts {
			if r.Device != storage.node.ID() || !(r.Path == names[0] && r.CID == cids[0] || r.Path == names[1] && r.CID == cids[1]) {
				t.Fatalf("unexpected receipt: %+v", r)
			}
		}
		maintenanceAt(t, e, time.Now())
		for _, cid := range cids {
			retained(t, e, cid, false)
		}
	}
}

func TestNoOriginalRetentionMakesStageImmediatelyEligible(t *testing.T) {
	e := testRepo(t, "immediate")
	retentionCommand(t, e, "repo", "rules", "--original-ttl", "none")
	cid := sourceMedia(t, e, "zero.jpg", []byte("stage immediately"))
	retentionCommand(t, e, "repo", "commit")
	maintenanceAt(t, e, time.Now())
	original(t, e, "zero.jpg", nil)
	retained(t, e, cid, true)
}

func TestOriginalRuleValidationKeepsPreviousValue(t *testing.T) {
	e := testRepo(t, "rules")
	if got := retentionCommand(t, e, "repo", "rules"); !strings.Contains(strings.ToLower(got), "off") && !strings.Contains(strings.ToLower(got), "full") {
		t.Fatalf("unexpected default: %s", got)
	}
	previous := retentionCommand(t, e, "repo", "rules", "--original-ttl", "7d")
	for _, value := range []string{"-7d", "later", "9223372036854775807d"} {
		if _, err := e.Do(t.Context(), "repo", "rules", "--original-ttl", value); err == nil {
			t.Errorf("accepted invalid TTL %q", value)
		}
		if got := retentionCommand(t, e, "repo", "rules"); got != previous {
			t.Fatalf("invalid value %q changed settings to %s", value, got)
		}
	}
}

func TestJobListPreservesUnknownLegacyACK(t *testing.T) {
	e := testRepo(t, "legacy")
	var old Job
	if err := json.Unmarshal([]byte(`{"Path":"photo","State":"received","CID":"old-cid"}`), &old); err != nil {
		t.Fatal(err)
	}
	if err := e.update(func(s *record) { s.Jobs = []Job{old} }); err != nil {
		t.Fatal(err)
	}
	want := "completed,ack-unknown\tphoto"
	if got := retentionCommand(t, e, "job", "list", "--all"); got != want {
		t.Fatalf("legacy job list: %q", got)
	}
}

func TestInterruptedScheduledCommitKeepsOriginalUntilPointerAccepted(t *testing.T) {
	for _, ttl := range []string{"none", "1h"} {
		t.Run(ttl, func(t *testing.T) {
			e := testRepo(t, "schedule")
			retentionCommand(t, e, "repo", "rules", "--original-ttl", ttl)
			data := []byte("scheduled source")
			cid := sourceMedia(t, e, "trip.jpg", data)
			lock := filepath.Join(e.root, ".git", "index.lock")
			if err := os.WriteFile(lock, []byte("external Git writer"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := e.commitAdditions(t.Context()); err == nil {
				t.Fatal("expected writer lock failure")
			}
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			future := time.Now().Add(2 * time.Hour)
			maintenanceAt(t, e, future)
			original(t, e, "trip.jpg", data)
			files, err := catalog.LocalFiles(e.root)
			if err != nil || len(files) != 0 {
				t.Fatal("unaccepted origin", files, err)
			}
			if err := e.commitAdditions(t.Context()); err != nil {
				t.Fatal(err)
			}
			blobs, err := catalog.List(e.root)
			if err != nil || len(blobs) != 1 || blobs[0].CID != cid {
				t.Fatal(blobs, err)
			}
			maintenanceAt(t, e, future)
			original(t, e, "trip.jpg", nil)
			retained(t, e, cid, true)
		})
	}
}

func TestPreJournalScheduledOriginStaysOnDevice(t *testing.T) {
	e := testRepo(t, "stranded")
	retentionCommand(t, e, "repo", "rules", "--original-ttl", "none")
	data := []byte("still in the worktree")
	sourceMedia(t, e, "photo.jpg", data)
	paths, err := catalog.Scan(t.Context(), e.root, e.node, nil)
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}
	// This recreates the old scheduler's pre-journal state: the baseline,
	// origin and CAR are durable; the pointer exists nowhere in Git or on disk.
	if err = gitstore.Untrack(e.root, paths); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(e.root, paths[0])); err != nil {
		t.Fatal(err)
	}
	maintenanceAt(t, e, time.Now().Add(time.Hour))
	original(t, e, "photo.jpg", data)
}

func TestPendingScheduledCopyRetainsSharedCAR(t *testing.T) {
	e := testRepo(t, "shared")
	data := []byte("shared immutable bytes")
	cid := sourceMedia(t, e, "first.jpg", data)
	retentionCommand(t, e, "repo", "commit")
	sourceMedia(t, e, "second.jpg", data)
	lock := filepath.Join(e.root, ".git", "index.lock")
	if err := os.WriteFile(lock, []byte("Git writer"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.commitAdditions(t.Context()); err == nil {
		t.Fatal("wanted lock failure")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	files, err := catalog.LocalFiles(e.root)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if err := e.releaseStages(t.Context(), files, map[catalog.Blob]bool{files[0].Blob: true}); err != nil {
		t.Fatal(err)
	}
	retained(t, e, cid, true)
	if err := e.commitAdditions(t.Context()); err != nil {
		t.Fatal(err)
	}
	files, err = catalog.LocalFiles(e.root)
	if err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	if err := e.releaseStages(t.Context(), files, map[catalog.Blob]bool{files[0].Blob: true, files[1].Blob: true}); err != nil {
		t.Fatal(err)
	}
	retained(t, e, cid, false)
}

func TestTTLRechecksStagedPointerAfterArchiveVerification(t *testing.T) {
	for _, committed := range []bool{false, true} {
		e := testRepo(t, "recheck")
		data := []byte("keep staged change")
		sourceMedia(t, e, "photo.jpg", data)
		check(t, catalog.StageReviewed(t.Context(), e.root, e.node, nil, nil, e.view().Rules, nil, nil))
		if committed {
			check(t, gitstore.Commit(e.root, "old pointer"))
		}
		files, err := catalog.LocalFiles(e.root)
		check(t, err)
		if len(files) != 1 {
			t.Fatal("missing source", files)
		}
		verified, err := e.verifyExpiry(t.Context(), files[0])
		check(t, err)
		if !verified {
			t.Fatal("CAR verification did not finish")
		}
		paths, err := gitstore.Tracked(e.root)
		check(t, err)
		check(t, gitstore.Untrack(e.root, paths))
		check(t, e.expireVerified(t.Context(), files, time.Now().Add(time.Hour)))
		original(t, e, "photo.jpg", data)
		check(t, gitstore.Stage(e.root, paths))
		check(t, e.expireVerified(t.Context(), files, time.Now().Add(time.Hour)))
		original(t, e, "photo.jpg", nil)
	}
}

func TestNextRetentionCheckUsesStagingDeadline(t *testing.T) {
	e := testRepo(t, "phone")
	now := time.Now()
	retentionCommand(t, e, "repo", "rules", "--original-ttl", "7d")
	next, err := e.NextRetentionCheck(now)
	if err != nil || !next.IsZero() {
		t.Fatalf("empty repository has deadline %v (%v)", next, err)
	}
	scheduledWrite(t, e, "photo.jpg", "photo")
	retentionCommand(t, e, "repo", "commit")
	files, err := catalog.LocalFiles(e.root)
	check(t, err)
	next, err = e.NextRetentionCheck(now)
	if err != nil || len(files) != 1 || !next.Equal(files[0].StagedAt.Add(7*24*time.Hour)) {
		t.Fatalf("unexpected expiry %v for %+v (%v)", next, files, err)
	}
	maintenanceAt(t, e, next.Add(time.Second))
	next, err = e.NextRetentionCheck(next.Add(time.Minute))
	if err != nil || !next.IsZero() {
		t.Fatalf("expired original requested another wake at %v (%v)", next, err)
	}
}

func TestManualStageRemovalPreservesTTLAndSharedContent(t *testing.T) {
	e := testRepo(t, "phone")
	data := []byte("identical staged bytes")
	retentionCommand(t, e, "repo", "rules", "--mime", "*/*", "--min-bytes", "0")
	cid := sourceMedia(t, e, "one.jpg", data)
	sourceMedia(t, e, "two.jpg", data)
	retentionCommand(t, e, "repo", "commit")
	originalHead, err := gitstore.Head(e.root)
	check(t, err)
	rows, err := catalog.LocalFiles(e.root)
	check(t, err)
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	if out := retentionCommand(t, e, "stage", "list", "--filter", "ONE"); !strings.Contains(out, "one.jpg") || strings.Contains(out, "two.jpg") {
		t.Fatal(out)
	}
	if _, err := e.Do(t.Context(), "stage", "remove", "one.jpg", "unknown.jpg"); err == nil {
		t.Fatal("accepted unknown path")
	}
	remaining := retentionCommand(t, e, "stage", "list")
	if !strings.Contains(remaining, "one.jpg") {
		t.Fatal("changed another stage on invalid input")
	}
	// A restored original has a different inode but the same verified bytes.
	check(t, os.WriteFile(filepath.Join(e.root, "replacement"), data, 0600))
	check(t, os.Rename(filepath.Join(e.root, "replacement"), filepath.Join(e.root, "one.jpg")))
	retentionCommand(t, e, "stage", "remove", "one.jpg")
	retained(t, e, cid, true)
	original(t, e, "one.jpg", data)
	// The other stage's original disappears. Removing both must not lose the
	// only remaining delivery archive unless the user specifically asks.
	check(t, os.Remove(filepath.Join(e.root, "two.jpg")))
	if _, err = e.Do(t.Context(), "stage", "remove", "two.jpg"); err == nil {
		t.Fatal("removed possible only copy")
	}
	retained(t, e, cid, true)
	retentionCommand(t, e, "stage", "remove", "--force", "two.jpg")
	retained(t, e, cid, false)
	retentionCommand(t, e, "stage", "remove", "one.jpg")
	retentionCommand(t, e, "repo", "rules", "--original-ttl", "none")
	maintenanceAt(t, e, time.Now().Add(24*time.Hour))
	original(t, e, "one.jpg", data)
	head, err := gitstore.Head(e.root)
	check(t, err)
	if head != originalHead {
		t.Fatal("stage removal changed Git history")
	}
	if got := retentionCommand(t, e, "stage", "list"); got != "No matching stages." {
		t.Fatal(got)
	}
	if got := retentionCommand(t, e, "stage", "list", "--all"); strings.Count(got, "removed\t") != 2 {
		t.Fatal(got)
	}
}
