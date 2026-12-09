package replica

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func startWindow(r *Repo, ctx context.Context, until time.Time) <-chan error {
	done := make(chan error, 1)
	go func() { done <- r.ScheduledWindow(ctx, until) }()
	return done
}
func runColdWindow(ctx context.Context, r *Repo, until time.Time) <-chan error {
	done := make(chan error, 1)
	go func() {
		err := r.ScheduledWindow(ctx, until)
		r.Close()
		done <- err
	}()
	return done
}

func windowResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("scheduled window did not finish")
		return nil
	}
}

func awaitHead(t *testing.T, r *Repo, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		r.peerWake.mu.Lock()
		head, _ := r.Heads()
		changed := r.peerWake.listenLocked()
		r.peerWake.mu.Unlock()
		if head == want {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("Git HEAD is %q, want %q", head, want)
		}
	}
}

func TestScheduledWindowDrainsRemoteAndKeepsReview(t *testing.T) {
	a, b, offline := sharedTest(t), sharedTest(t), sharedTest(t)
	pa, pb, pc := peerFor(a), peerFor(b), peerFor(offline)
	must(t, a.Peer(pc, false))
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	must(t, offline.Peer(pa, false))
	// The saved manual selection excludes b. The offline peer must not stop
	// the scheduled metadata exchange or the later blob transfer.
	must(t, a.Sync([]Peer{pc}))
	offline.Close()
	data := strings.Repeat("x", chunkSize) + "tail"
	putFile(t, a, "photo.jpg", data)
	must(t, a.FileAction("photo.jpg", "Add"))
	must(t, a.commit())
	waitComplete(t, a)
	putFile(t, a, "draft.txt", "review me")
	must(t, a.FileAction("draft.txt", "Add"))
	putFile(t, a, "private.txt", "unstaged")
	head, _ := a.Heads()

	// Hold the receiver's checkout across the discovery deadline. Git is
	// acknowledged first and the sender still has to serve the photo.
	b.treeMu.Lock()
	unlocked := false
	defer func() {
		if !unlocked {
			b.treeMu.Unlock()
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	until := time.Now().Add(250 * time.Millisecond)
	done := startWindow(a, ctx, until)
	awaitHead(t, b, head)
	<-time.After(time.Until(until.Add(50 * time.Millisecond)))
	select {
	case err := <-done:
		t.Fatalf("sender closed before checkout: %v", err)
	default:
	}
	b.treeMu.Unlock()
	unlocked = true
	must(t, windowResult(t, done))
	if h, c := b.Heads(); h != head || c != head {
		t.Fatalf("sender released before verified checkpoint: %q, %q", h, c)
	}
	wantFile(t, b, "photo.jpg", data)
	for _, p := range []string{"draft.txt", "private.txt"} {
		if _, err := os.Stat(filepath.Join(b.Folder, p)); !os.IsNotExist(err) {
			t.Fatalf("published local change %q: %v", p, err)
		}
	}
	if a.StagedCount() != 1 || !slices.Equal(a.Config().Session, []string{pc.ID}) {
		t.Fatalf("manual review or selection changed: %d, %v", a.StagedCount(), a.Config().Session)
	}
}

func TestScheduledLateWindowCompletesBothPeers(t *testing.T) {
	for _, lateLeads := range []bool{false, true} {
		t.Run(map[bool]string{true: "later-peer-initiates", false: "earlier-peer-initiates"}[lateLeads], func(t *testing.T) {
			early, late := sharedTest(t), sharedTest(t)
			if (late.ID < early.ID) != lateLeads {
				early, late = late, early
			}
			pe, pl := peerFor(early), peerFor(late)
			must(t, early.Peer(pl, false))
			must(t, late.Peer(pe, false))
			// Independent HEADs require a merge. A simultaneous merge on both
			// phones would produce conflicting Git publications.
			putFile(t, early, "early.txt", "first")
			must(t, early.StageAll())
			must(t, early.CommitSync(nil))
			waitComplete(t, early)
			putFile(t, late, "late.jpg", "second")
			must(t, late.StageAll())
			must(t, late.CommitSync(nil))
			waitComplete(t, late)
			late.Close()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			until := time.Now().Add(time.Minute)
			left := runColdWindow(ctx, early, until)
			// Wait for the one failed ping before the later listener opens.
			for deadline := time.Now().Add(2 * time.Second); ; {
				failed := false
				for _, e := range early.log.Events("", 2000) {
					if strings.HasPrefix(e.Message, "Scheduled ping") {
						failed = true
						break
					}
				}
				if failed {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("missing initial offline ping")
				}
				time.Sleep(5 * time.Millisecond)
			}
			reopened, err := openReplica(late.Root, "", "", &Journal{}, systemPeerNetwork(), true)
			must(t, err)
			defer reopened.Close()
			right := runColdWindow(ctx, reopened, until)
			must(t, windowResult(t, left))
			must(t, windowResult(t, right))
			wantFile(t, early, "late.jpg", "second")
			wantFile(t, reopened, "early.txt", "first")
			h, c := early.Heads()
			h2, c2 := reopened.Heads()
			if h == "" || h != c || h != h2 || h != c2 {
				t.Fatalf("unverified merge %q/%q and %q/%q", h, c, h2, c2)
			}
		})
	}
}

func TestScheduledWindowStopsIdleListener(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	must(t, a.Peer(peerFor(b), false))
	b.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := startWindow(a, ctx, time.Now().Add(time.Hour))
	time.Sleep(25 * time.Millisecond)
	cancel()
	if err := windowResult(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("stop: %v", err)
	}
}

func TestColdScheduledWindowRecoversOldRestoreThenSkipsVerifiedIndex(t *testing.T) {
	a, b := sharedTest(t), sharedTest(t)
	pa, pb := peerFor(a), peerFor(b)
	must(t, a.Peer(pb, false))
	must(t, b.Peer(pa, false))
	const name = "photo.jpg"
	putFile(t, a, name, "restored bytes")
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{pb}))
	waitComplete(t, b)
	b.Close()

	// Reproduce a 0.3.8 process death after Restore removed the missing
	// path's baseline, but before a transfer replaced its working bytes.
	cfg := b.Config()
	cfg.CheckoutCheckpointMigrated = false
	must(t, b.saveCfg(cfg))
	must(t, os.Remove(filepath.Join(b.Folder, name)))
	must(t, writeJSON(filepath.Join(b.Root, "checkout.json"), map[string]string{}))
	before, _ := b.Heads()
	openCold := func() *Repo {
		t.Helper()
		r, err := openReplica(b.Root, "", "", &Journal{}, systemPeerNetwork(), true)
		must(t, err)
		if r.index != nil {
			t.Fatal("idle wake decoded the block index")
		}
		t.Cleanup(r.Close)
		return r
	}
	r := openCold()
	if h, c := r.Heads(); h != before || c != h {
		t.Fatalf("legacy fixture: %q, %q", h, c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	must(t, r.ScheduledWindow(ctx, time.Now().Add(time.Minute)))
	wantFile(t, r, name, "restored bytes")
	if !r.Config().CheckoutCheckpointMigrated {
		t.Fatal("checkout migration was not recorded")
	}
	r.Close()

	r = openCold()
	must(t, r.ScheduledWindow(ctx, time.Now().Add(time.Minute)))
	if r.index != nil {
		t.Fatal("verified equal-HEAD wake decoded the block index")
	}
}

func TestScheduledFailedCheckoutReleasesSender(t *testing.T) {
	a, b := openTest(t, "phone"), openTest(t, "tablet")
	must(t, a.Peer(peerFor(b), false))
	must(t, b.Peer(peerFor(a), false))
	must(t, a.Add("lost.jpg", strings.NewReader("lost")))
	must(t, a.Mark([]string{"lost.jpg"}, "Stage"))
	must(t, a.CommitSync(nil))
	must(t, os.Remove(filepath.Join(a.blocks, blockID([]byte("lost")))))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := windowResult(t, startWindow(a, ctx, time.Now().Add(time.Minute)))
	if err == nil || !strings.Contains(err.Error(), "checkout") {
		t.Fatalf("missing blob did not end scheduled checkout: %v", err)
	}
	if h, old := b.Heads(); h == "" || h == old {
		t.Fatalf("advanced past missing bytes %q, %q", h, old)
	}
}

func TestScheduledConflictingPeerDoesNotPreventHealthyExchange(t *testing.T) {
	a, b, c := sharedTest(t), sharedTest(t), sharedTest(t)
	for _, p := range []*Repo{b, c} {
		must(t, a.Peer(peerFor(p), false))
		must(t, p.Peer(peerFor(a), false))
	}
	putFile(t, a, "note.md", "base")
	must(t, a.StageAll())
	must(t, a.CommitSync([]Peer{peerFor(b)}))
	waitComplete(t, b)
	for i, p := range []*Repo{a, b} {
		putFile(t, p, "note.md", []string{"here", "there"}[i])
		must(t, p.StageAll())
		must(t, p.CommitSync(nil))
		waitComplete(t, p)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := a.ScheduledWindow(ctx, time.Now().Add(time.Minute))
	if err == nil || !a.Conflict() {
		t.Fatalf("missing conflict: %v", err)
	}
	wantFile(t, c, "note.md", "here")
}

func TestThreeScheduledWindowsPublishOneMergedHistory(t *testing.T) {
	peers := []*Repo{sharedTest(t), sharedTest(t), sharedTest(t)}
	names := []string{"phone.md", "tablet.md", "laptop.md"}
	for i, r := range peers {
		for _, p := range peers {
			if p != r {
				must(t, r.Peer(peerFor(p), false))
			}
		}
		putFile(t, r, names[i], names[i])
		must(t, r.StageAll())
		must(t, r.CommitSync(nil))
		waitComplete(t, r)
	}
	for i, r := range peers {
		r.Close()
		reopened, err := openReplica(r.Root, "", "", &Journal{}, systemPeerNetwork(), true)
		must(t, err)
		peers[i] = reopened
		t.Cleanup(reopened.Close)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var running []<-chan error
	for _, r := range peers {
		running = append(running, runColdWindow(ctx, r, time.Now().Add(time.Minute)))
	}
	for _, done := range running {
		must(t, windowResult(t, done))
	}
	head, _ := peers[0].Heads()
	for _, r := range peers {
		if h, old := r.Heads(); h != head || old != head {
			t.Fatalf("HEAD %q checkpoint %q, want %q", h, old, head)
		}
		for _, name := range names {
			wantFile(t, r, name, name)
		}
	}
}
