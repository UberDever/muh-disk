package replica

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setLocalSince(t *testing.T, r *Repo, p string, since int64) {
	t.Helper()
	r.index.mu.Lock()
	defer r.index.mu.Unlock()
	f := r.index.paths[p]
	if f == nil {
		t.Fatal("no local locator for", p)
	}
	f.Since = since
	must(t, f.save(filepath.Join(r.index.dir, digest([]byte(p))+".sexpr")))
}

func registry(t *testing.T, r *Repo) map[string][]byte {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := r.db.Entries("HEAD")
	must(t, err)
	return entries
}

func archiveTestNode(t *testing.T, r *Repo, p string) Node {
	t.Helper()
	n, _, err := (mimePolicy{}).parseNode(p, registry(t, r)[p])
	must(t, err)
	return n
}

func archivedContent(t *testing.T, folder, p, want string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(folder, p))
	must(t, err)
	if string(b) != want {
		t.Fatalf("archive %s = %q, want %q", p, b, want)
	}
}

func TestArchiveUsesLocalResidenceAndPreservesReview(t *testing.T) {
	r := sharedTest(t)
	archive := filepath.Join(t.TempDir(), "photos-history")
	must(t, r.ConfigureArchive(archive, DefaultArchiveDays))
	const old = "album/old.jpg"
	putFile(t, r, old, "old")
	putFile(t, r, "new.jpg", "new")
	putFile(t, r, "remove.jpg", "staged removal")
	putFile(t, r, "day.md", "inline")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	now := time.Now().Truncate(time.Second)
	cutoff := now.Unix() - DefaultArchiveDays*secondsPerDay
	setLocalSince(t, r, old, cutoff)
	setLocalSince(t, r, "remove.jpg", cutoff-100)
	setLocalSince(t, r, "new.jpg", cutoff+1800)
	longAgo := now.AddDate(-5, 0, 0)
	must(t, os.Chtimes(filepath.Join(r.Folder, "new.jpg"), longAgo, longAgo))
	putFile(t, r, "owner.md", "draft")
	must(t, r.FileAction("owner.md", "Add"))
	must(t, r.FileAction("remove.jpg", "Remove"))
	must(t, r.runArchive(context.Background(), true, now))
	waitComplete(t, r)
	entries := registry(t, r)
	if len(entries) != 3 || entries[old] != nil || entries["owner.md"] != nil || string(entries["day.md"]) != "inline" || entries["new.jpg"] == nil || entries["remove.jpg"] == nil {
		t.Fatalf("archive committed unintended paths: %v", entries)
	}
	archivedContent(t, archive, old, "old")
	wantFile(t, r, old, "old")
	if r.StagedCount() != 2 || fileState(t, r, "owner.md") != Staged || fileState(t, r, "remove.jpg") != Removed {
		t.Fatal("owner's review changed")
	}
	if cfg := r.Config(); cfg.ArchiveLastRun != now.Unix() || cfg.ArchiveNextRun != now.Unix()+1800 {
		t.Fatalf("unexpected schedule: %+v", cfg)
	}
	head, _ := r.Heads()
	must(t, r.runArchive(context.Background(), true, now.Add(29*time.Minute)))
	if h, _ := r.Heads(); h != head {
		t.Fatal("scheduled job ran before the next expiry")
	}
	must(t, r.runArchive(context.Background(), true, now.Add(30*time.Minute)))
	archivedContent(t, archive, "new.jpg", "new")
	must(t, r.ConfigureArchive("", 0))
	if cfg := r.Config(); cfg.ArchiveFolder != "" || cfg.ArchiveNextRun != 0 {
		t.Fatal(cfg)
	}
	must(t, r.RunArchiveIfDue())
}

func TestArchiveRetryVerifiesExistingCopyAndBothSources(t *testing.T) {
	r := sharedTest(t)
	archive := t.TempDir()
	must(t, r.ConfigureArchive(archive, 1))
	for p, data := range map[string]string{"reuse.jpg": "photo", "collision.jpg": "correct", "edited.jpg": "abc", "absent.jpg": "missing"} {
		putFile(t, r, p, data)
	}
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	for p := range registry(t, r) {
		setLocalSince(t, r, p, time.Now().Unix()-2*secondsPerDay)
	}
	// A process may die between exclusive publication and its Git commit.
	for p, data := range map[string]string{"reuse.jpg": "photo", "collision.jpg": "differs", "edited.jpg": "abc", "absent.jpg": "missing"} {
		must(t, os.WriteFile(filepath.Join(archive, p), []byte(data), 0600))
	}
	reuse, err := os.Stat(filepath.Join(archive, "reuse.jpg"))
	must(t, err)
	r.Close()
	again, err := OpenFolder(r.Root, r.Folder, &Journal{})
	must(t, err)
	defer again.Close()
	putFile(t, again, "edited.jpg", "xyz")
	must(t, os.Remove(filepath.Join(again.Folder, "absent.jpg")))
	if err := again.RunArchiveIfDue(); err == nil {
		t.Fatal("missing source, modified source and archive collision were ignored")
	}
	entries := registry(t, again)
	if entries["reuse.jpg"] != nil || len(entries) != 3 {
		t.Fatalf("wrong archive removals: %v", entries)
	}
	for _, p := range []string{"edited.jpg", "absent.jpg"} {
		n := archiveTestNode(t, again, p)
		if since := again.index.residentSince(p, n); since != 0 {
			t.Errorf("%s retained %d after local bytes disappeared", p, since)
		}
	}
	archivedContent(t, archive, "collision.jpg", "differs")
	after, err := os.Stat(filepath.Join(archive, "reuse.jpg"))
	must(t, err)
	if !sameRegularFile(reuse, after) {
		t.Fatal("matching archive copy was replaced")
	}
	if cfg := again.Config(); cfg.ArchiveLastRun != 0 || cfg.ArchiveNextRun <= time.Now().Unix() {
		t.Fatal(cfg)
	}
	must(t, os.Remove(filepath.Join(archive, "collision.jpg")))
	putFile(t, again, "absent.jpg", "missing")
	putFile(t, again, "edited.jpg", "abc")
	must(t, again.RunArchive())
	entries = registry(t, again)
	if len(entries) != 2 || entries["collision.jpg"] != nil || entries["edited.jpg"] == nil || entries["absent.jpg"] == nil {
		t.Fatalf("reappearing sources inherited the lost residence: %v", entries)
	}
	archivedContent(t, archive, "collision.jpg", "correct")
}

func TestArchiveRechecksCurrentNodeAndDestination(t *testing.T) {
	r := sharedTest(t)
	archive := t.TempDir()
	must(t, r.ConfigureArchive(archive, 1))
	for _, p := range []string{"changed.jpg", "copy.jpg", "staged.jpg", "source.jpg"} {
		putFile(t, r, p, p)
	}
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	src, err := os.OpenRoot(r.Folder)
	must(t, err)
	defer src.Close()
	dst, err := os.OpenRoot(archive)
	must(t, err)
	defer dst.Close()
	verified := make(map[string]archiveCopy)
	cutoff := time.Now().Unix() - secondsPerDay
	for p := range registry(t, r) {
		n := archiveTestNode(t, r, p)
		setLocalSince(t, r, p, cutoff-1)
		proof, err := r.copyToArchive(r.ctx, src, dst, p, n)
		must(t, err)
		verified[p] = proof
	}
	putFile(t, r, "changed.jpg", "replacement at same path")
	must(t, r.FileAction("changed.jpg", "Add"))
	must(t, r.CommitSync(nil))
	must(t, r.FileAction("staged.jpg", "Remove"))
	must(t, os.WriteFile(filepath.Join(archive, "copy.jpg"), []byte("different copy"), 0600))
	putFile(t, r, "source.jpg", "new local edit")
	count, err := r.commitArchive(r.ctx, r.Config(), cutoff, verified)
	if err == nil || count != 0 || len(registry(t, r)) != 4 || r.StagedCount() != 1 {
		t.Fatalf("changed data removed: count %d, err %v", count, err)
	}
}

func TestArchiveRejectsOverlapsAndLinks(t *testing.T) {
	r := sharedTest(t)
	other := sharedTest(t)
	archive := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	must(t, os.Symlink(archive, link))
	for _, folder := range []string{r.Folder, filepath.Dir(r.Folder), filepath.Join(r.Folder, "inside"), filepath.Join(r.Root, "private"), filepath.Join(other.Folder, "more"), link} {
		if err := r.ConfigureArchive(folder, 1); err == nil {
			t.Errorf("accepted archive directory %s", folder)
		}
	}
	must(t, r.ConfigureArchive(archive, 1))
	const p = "album/p.jpg"
	putFile(t, r, p, "committed")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	setLocalSince(t, r, p, time.Now().Unix()-2*secondsPerDay)
	outside := t.TempDir()
	must(t, os.Symlink(outside, filepath.Join(archive, "album")))
	if err := r.RunArchive(); err == nil || registry(t, r)[p] == nil {
		t.Fatal("followed archive symlink", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "p.jpg")); !os.IsNotExist(err) {
		t.Fatal("wrote outside archive", err)
	}
	must(t, os.Remove(filepath.Join(archive, "album")))
	must(t, os.Mkdir(filepath.Join(archive, "album"), 0700))
	must(t, os.Link(filepath.Join(r.Folder, p), filepath.Join(archive, p)))
	if err := r.RunArchive(); err == nil || registry(t, r)[p] == nil {
		t.Fatal("accepted a hard link to the mutable source", err)
	}
	must(t, os.Mkdir(filepath.Join(archive, ".muh-disk"), 0700))
	if err := r.RunArchive(); err == nil || registry(t, r)[p] == nil {
		t.Fatal("accepted a destination converted to another repository", err)
	}
}

func TestArchiveResidenceOnVerifiedCopiesAndUpgrade(t *testing.T) {
	r := sharedTest(t)
	putFile(t, r, "one.jpg", "payload")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	n := archiveTestNode(t, r, "one.jpg")
	old := time.Now().Unix() - 3*secondsPerDay
	setLocalSince(t, r, "one.jpg", old)
	putFile(t, r, "two.jpg", "payload")
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	if since := r.index.residentSince("two.jpg", n); since != old {
		t.Fatalf("duplicate lost verified residence: %d", since)
	}
	putFile(t, r, "one.jpg", "new")
	putFile(t, r, "two.jpg", "new")
	putFile(t, r, "three.jpg", "payload")
	must(t, r.FileAction("three.jpg", "Add"))
	if since := r.index.residentSince("three.jpg", n); since <= old {
		t.Fatal("stale locators lent a residence date")
	}
	// The four-field locator from an older app lacks a receipt date. A new
	// installation must verify matching bytes and start its own local clock.
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	setLocalSince(t, r, "three.jpg", 0)
	r.Close()
	again, err := OpenFolder(r.Root, r.Folder, &Journal{})
	must(t, err)
	defer again.Close()
	must(t, again.checkoutFiles())
	if since := again.index.residentSince("three.jpg", n); since <= old {
		t.Fatalf("unknown legacy age trusted: %d", since)
	}
}

func TestArchiveOfflineFollowsNextManualSync(t *testing.T) {
	phone, tablet := sharedTest(t), sharedTest(t)
	must(t, phone.Peer(peerFor(tablet), false))
	must(t, tablet.Peer(peerFor(phone), false))
	putFile(t, phone, "p.jpg", "from the phone")
	must(t, phone.StageAll())
	must(t, phone.CommitSync(nil))
	waitComplete(t, phone)
	old := time.Now().Unix() - 91*secondsPerDay
	setLocalSince(t, phone, "p.jpg", old)
	must(t, tablet.Sync([]Peer{peerFor(phone)}))
	waitComplete(t, tablet)
	archive := t.TempDir()
	must(t, tablet.ConfigureArchive(archive, 90))
	must(t, tablet.RunArchive())
	if registry(t, tablet)["p.jpg"] == nil {
		t.Fatal("tablet inherited the phone's clock")
	}
	setLocalSince(t, tablet, "p.jpg", old)
	must(t, tablet.RunArchive())
	waitComplete(t, tablet)
	if registry(t, tablet)["p.jpg"] != nil || registry(t, phone)["p.jpg"] == nil {
		t.Fatal("archive did not create an offline local removal")
	}
	wantFile(t, tablet, "p.jpg", "from the phone")
	must(t, phone.Sync([]Peer{peerFor(tablet)}))
	waitComplete(t, phone)
	if registry(t, phone)["p.jpg"] != nil {
		t.Fatal("phone did not receive archive commit")
	}
	archivedContent(t, archive, "p.jpg", "from the phone")
	must(t, tablet.CollectGarbage())
	if _, err := os.Stat(filepath.Join(tablet.Folder, "p.jpg")); !os.IsNotExist(err) {
		t.Fatal("GC retained the archived source", err)
	}
	archivedContent(t, archive, "p.jpg", "from the phone")
	putFile(t, phone, "p.jpg", "from the phone")
	must(t, phone.StageAll())
	must(t, phone.CommitSync([]Peer{peerFor(tablet)}))
	waitComplete(t, tablet)
	if since := tablet.index.residentSince("p.jpg", archiveTestNode(t, tablet, "p.jpg")); since <= old {
		t.Fatal("redownload after GC inherited old receipt date", since)
	}
	must(t, tablet.RunArchive())
	if registry(t, tablet)["p.jpg"] == nil {
		t.Fatal("archived a freshly re-downloaded blob")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	next := tablet.Config().ArchiveNextRun
	if err := tablet.runArchive(ctx, true, time.Unix(next, 0)); !errors.Is(err, context.Canceled) || tablet.Config().ArchiveNextRun != next {
		t.Fatal("interruption advanced the persistent schedule", err)
	}
}

func TestArchiveInterruptedBatchesMakeDurableProgress(t *testing.T) {
	r := sharedTest(t)
	must(t, r.ConfigureArchive(t.TempDir(), 1))
	for i := 0; i <= archiveBatchSize; i++ {
		p := fmt.Sprintf("%03d.jpg", i)
		putFile(t, r, p, p)
	}
	must(t, r.StageAll())
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	r.Close()
	// Match a cold Android job. Its cancellation cannot race any UI callback.
	job, err := openRepo(r.Root, r.Config().Name, r.Folder, &Journal{}, nil)
	must(t, err)
	defer job.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	job.log.Notify = func() {
		events := job.log.Events(job.Root, 1)
		if len(events) > 0 && strings.HasPrefix(events[0].Message, "Archived ") {
			cancel()
		}
	}
	now := time.Now().Add(48 * time.Hour)
	if err := job.runArchive(ctx, true, now); !errors.Is(err, context.Canceled) {
		t.Fatal("expected cancelled job", err)
	}
	if left := len(registry(t, job)); left != 1 || job.Config().ArchiveNextRun != 0 {
		t.Fatal("committed batch or pending deadline lost", left, job.Config())
	}
	must(t, job.runArchive(context.Background(), true, now))
	if left := len(registry(t, job)); left != 0 {
		t.Fatal("retry did not finish remaining paths", left)
	}
}

func TestOverflowArchiveAndGC(t *testing.T) {
	r := sharedTest(t)
	archive := t.TempDir()
	must(t, r.ConfigureArchive(archive, DefaultArchiveDays))
	value := strings.Repeat("x", noteLimit+1)
	must(t, r.Add("big.txt", strings.NewReader(value)))
	must(t, r.Mark([]string{"big.txt"}, "Stage"))
	must(t, r.CommitSync(nil))
	waitComplete(t, r)
	now := time.Now()
	setLocalSince(t, r, "big.txt", now.Unix()-DefaultArchiveDays*secondsPerDay)
	must(t, r.runArchive(t.Context(), true, now))
	waitComplete(t, r)
	archivedContent(t, archive, "big.txt", value)
	must(t, r.CollectGarbage())
	if _, err := os.Stat(filepath.Join(r.Folder, "big.txt")); !os.IsNotExist(err) {
		t.Fatal("retired file still present", err)
	}
	archivedContent(t, archive, "big.txt", value)
}
