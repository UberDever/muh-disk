package replica

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

type Transfer struct {
	Modified           time.Time // Local destination at checkout. Zero for a missing file.
	Path, State, Error string
	Done, Size         int64
}
type task struct {
	Transfer
	n      Node
	cancel context.CancelFunc
	run    uint64
}

var errMissingBlock = errors.New("required block is missing")

func (r *Repo) block(ctx context.Context, id string, peers []Peer, max int64) ([]byte, error) {
	if b, err := r.localBlock(id, max); err == nil {
		return b, nil
	}
	var last error
	window, _ := ctx.Value(windowContextKey{}).(*peerWindow)
	for i, peer := range peers {
		if window != nil && !r.peerWake.canFetch(window, peer.ID) {
			continue
		}
		b, _, e := r.request(ctx, peer, "GET", "/ipfs/"+id+"?format=raw", "", nil, max)
		if e == nil && blockID(b) != id {
			e = errors.New("IPFS block hash mismatch")
		}
		if e == nil {
			if r.Folder == "" {
				e = atomicWrite(filepath.Join(r.blocks, id), b)
			}
			if e == nil {
				r.event("detail", fmt.Sprintf("Received IPFS block %s from %s", id, peer.Label()))
			}
			if i > 0 && ctx.Value(blockPoolKey{}) != nil {
				peers[0], peers[i] = peers[i], peers[0]
			}
			return b, e
		}
		var response *peerResponseError
		if !errors.As(e, &response) || response.code != http.StatusNotFound {
			last = e
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if window != nil && response == nil {
			r.peerWake.disconnected(window, peer.ID)
		}
	}
	if last != nil {
		return nil, last
	}
	return nil, fmt.Errorf("%w: %s", errMissingBlock, id)
}
func (r *Repo) streamBlob(ctx context.Context, n Node, peers []Peer, dst io.Writer, progress func(int64)) ([]byte, error) {
	pool := make(blockPool)
	defer pool.close()
	ctx = context.WithValue(ctx, blockPoolKey{}, pool)
	peers = slices.Clone(peers)
	raw, e := r.block(ctx, n.Manifest, peers, manifestLimit)
	if e != nil {
		return nil, e
	}
	ids, e := manifestChunks(raw, n.Size)
	if e != nil {
		return nil, e
	}
	h := sha256.New()
	w := io.MultiWriter(dst, h)
	var count int64
	for _, id := range ids {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		b, err := r.block(ctx, id, peers, chunkSize)
		if err != nil {
			return nil, err
		}
		if int64(len(b)) != min(int64(chunkSize), n.Size-count) {
			return nil, errors.New("invalid block length")
		}
		if _, e = w.Write(b); e != nil {
			return nil, e
		}
		count += int64(len(b))
		progress(count)
	}
	if count != n.Size || hex.EncodeToString(h.Sum(nil)) != n.SHA256 {
		return nil, errors.New("blob verification failed")
	}
	return raw, nil
}

func (r *Repo) assemble(ctx context.Context, n Node, peers []Peer, progress func(int64)) error {
	dir := filepath.Join(r.store, "files")
	f, e := os.CreateTemp(dir, "*.tmp")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, e = r.streamBlob(ctx, n, peers, f, progress); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	return os.Rename(f.Name(), filepath.Join(dir, n.SHA256))
}
func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
func (r *Repo) assembleLocal(n Node) error { return r.assemble(r.ctx, n, nil, func(int64) {}) }
func (r *Repo) Transfers() []Transfer {
	r.mu.Lock()
	out := r.transferSnapshot()
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func (r *Repo) transferSnapshot() []Transfer {
	out := make([]Transfer, 0, len(r.jobs))
	for _, j := range r.jobs {
		out = append(out, j.Transfer)
	}
	return out
}

// TransferChanges compares against the UI's last snapshot in any sort order.
// On contention the caller keeps its rows and retries on a later frame.
func (r *Repo) TransferChanges(prev []Transfer) (rows []Transfer, changed, ready bool) {
	if !r.mu.TryLock() {
		return prev, false, false
	}
	defer r.mu.Unlock()
	if prev != nil && len(prev) == len(r.jobs) {
		changed = false
		for _, v := range prev {
			if j := r.jobs[v.Path]; j == nil || j.Transfer != v {
				changed = true
				break
			}
		}
		if !changed {
			return prev, false, true
		}
	}
	return r.transferSnapshot(), true, true
}

// An equal-HEAD sync can finish while this device checks any pending blobs.
func (r *Repo) requestPlan() {
	head, old := r.Heads()
	if !r.checkoutPending(head, old) {
		return
	}
	select {
	case r.replan <- struct{}{}:
	default:
	}
}

func (r *Repo) checkoutPending(head, old string) bool {
	return head != old || (head != "" && r.Folder != "" && !r.configView.Load().CheckoutCheckpointMigrated)
}

func (r *Repo) planPendingLocked() error {
	head, old := r.Heads()
	if !r.checkoutPending(head, old) {
		return nil
	}
	if head == old {
		// Before 0.3.9 Restore could remove a checkout record while leaving
		// the verified ref at HEAD. Inspect that older bookkeeping once.
		previous, err := r.checkoutBaseline()
		if err != nil {
			return err
		}
		entries, err := r.db.Entries(head)
		if err != nil {
			return err
		}
		for p, b := range entries {
			if d := r.drafts[p]; d.Staged && d.Remove {
				continue
			}
			want, err := r.contentID(p, b)
			if err != nil {
				return err
			}
			if checkedOutHash(previous[p]) != want {
				if err := r.invalidateCheckoutLocked(head); err != nil {
					return err
				}
				return r.planLocked()
			}
		}
		return r.markCheckpointMigratedLocked()
	}
	return r.planLocked()
}
func (r *Repo) planLoop() {
	defer r.checkoutWG.Done()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.replan:
			r.mu.Lock()
			err := r.planPendingLocked()
			r.mu.Unlock()
			if err != nil {
				head, _ := r.Heads()
				r.peerWake.fail(head, err)
				r.event("error", "Plan blob transfers: "+err.Error())
			}
		}
	}
}
func (r *Repo) planLocked() (err error) {
	defer func() {
		if err != nil {
			head, _ := r.Heads()
			r.peerWake.fail(head, err)
		}
	}()
	target, e := r.db.Ref("HEAD")
	if e != nil || target == "" {
		return e
	}
	old, e := r.db.Ref(gitdb.Checkpoint)
	if e != nil {
		return e
	}
	r.peerWake.fail("", nil)
	if r.Folder != "" {
		if e := r.prepareIndex(); e != nil {
			return e
		}
		if r.target != target && len(r.jobs) > 0 {
			entries, err := r.db.SelectedAt(target, slices.Collect(maps.Keys(r.jobs)))
			if err != nil {
				return err
			}
			for p, j := range r.jobs {
				if data, ok := entries[p]; !ok || !r.sameNode(p, data, j.n) {
					if j.cancel != nil {
						j.cancel()
					}
					delete(r.jobs, p)
				}
			}
		}
		r.target = target
		// A new manual sync can retry a transfer that failed or was cancelled.
		for p, j := range r.jobs {
			if j.State == "Failed" || j.State == "Cancelled" {
				delete(r.jobs, p)
			}
		}
		r.requestCheckout()
		return nil
	}
	if old == target {
		if r.target != target {
			for p, j := range r.jobs {
				if j.cancel != nil {
					j.cancel()
				}
				delete(r.jobs, p)
			}
			r.target = target
		}
		return nil
	}
	entries, e := r.db.Changed(old, target)
	if e != nil {
		return e
	}
	r.target = target
	for p, j := range r.jobs {
		data, ok := entries[p]
		if !ok || !r.sameNode(p, data, j.n) {
			if j.cancel != nil {
				j.cancel()
			}
			delete(r.jobs, p)
		}
	}
	for p, b := range entries {
		n, blob, e := r.parseNode(p, b)
		if e != nil {
			return e
		}
		if !blob {
			continue
		}
		if st, e := os.Stat(filepath.Join(r.store, "files", n.SHA256)); e == nil && st.Size() == n.Size {
			if j := r.jobs[p]; j != nil && j.State != "Complete" {
				if j.cancel != nil {
					j.cancel()
				}
				j.run++
				j.State = "Complete"
				j.Done = n.Size
			}
			continue
		}
		j := r.jobs[p]
		if j == nil {
			j = &task{Transfer: Transfer{Path: p, Size: n.Size}, n: n}
			r.jobs[p] = j
		}
		if j.State != "Receiving" && j.State != "Queued" {
			r.startLocked(j)
		}
	}
	return r.finishLocked()
}
func (r mimePolicy) sameNode(p string, b []byte, n Node) bool {
	other, ok, e := r.parseNode(p, b)
	return ok && e == nil && other == n
}
func (r *Repo) finishLocked() error {
	for _, j := range r.jobs {
		if j.State != "Complete" {
			return nil
		}
	}
	if r.target == "" {
		return nil
	}
	if r.Folder != "" {
		r.requestCheckout()
		return nil
	}
	if e := r.db.SetRef(gitdb.Checkpoint, r.target); e != nil {
		return e
	}
	old := r.target
	r.checkpoint.Store(&old)
	r.peerWake.notify()
	r.event("result", fmt.Sprintf("Blob sync complete · %.8s", r.target))
	return nil
}
func (r *Repo) Control(paths []string, retry bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.controlLocked(paths, retry)
}

func (r *Repo) controlLocked(paths []string, retry bool) {
	if retry {
		r.peerWake.manualSync()
	}
	for _, p := range paths {
		j := r.jobs[p]
		if j == nil || j.State == "Complete" {
			continue
		}
		if j.cancel != nil {
			j.cancel()
		}
		j.run++
		if retry {
			r.startLocked(j)
		} else {
			j.State = "Cancelled"
			r.peerWake.fail(r.target, fmt.Errorf("transfer cancelled: %s", p))
			r.event("warning", "Cancelled "+p)
		}
	}
}

type queuedTransfer struct {
	job        *task
	generation uint64
	parent     context.Context
}

func (r *Repo) startLocked(j *task) {
	parent := r.peerWake.transferContext(r.ctx)
	if parent.Err() != nil {
		return
	}
	j.cancel = nil
	j.run++
	j.State = "Queued"
	j.Done = 0
	j.Error = ""
	r.event("info", "Queued "+j.Path)
	r.queue = append(r.queue, queuedTransfer{j, j.run, parent})
	r.dispatchLocked()
}

func (r *Repo) dispatchLocked() {
	for r.running < 2 && len(r.queue) > 0 {
		q := r.queue[0]
		r.queue[0] = queuedTransfer{}
		r.queue = r.queue[1:]
		j := q.job
		if r.jobs[j.Path] != j || j.run != q.generation {
			continue
		}
		if q.parent.Err() != nil {
			j.State = "Cancelled"
			r.peerWake.fail(r.target, q.parent.Err())
			continue
		}
		r.running++
		r.runTransferLocked(j, q.generation, q.parent)
	}
}

func (r *Repo) runTransferLocked(j *task, generation uint64, parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	j.cancel = cancel
	peers := r.Config().Peers
	// A cancelled or superseded worker can still own an open transfer file.
	r.activity.RLock()
	r.workers.Add(1)
	r.peerWake.startWork()
	go func() {
		defer r.workers.Done()
		defer r.activity.RUnlock()
		defer cancel()
		defer func() {
			r.mu.Lock()
			if ctx.Err() != nil && j.run == generation && r.jobs[j.Path] == j {
				j.State = "Cancelled"
				r.peerWake.fail(r.target, ctx.Err())
			}
			r.running--
			r.dispatchLocked()
			r.mu.Unlock()
			r.peerWake.endWork()
		}()
		r.mu.Lock()
		if j.run != generation || ctx.Err() != nil || r.jobs[j.Path] != j {
			r.mu.Unlock()
			return
		}
		j.State = "Receiving"
		r.event("info", "Receiving "+j.Path)
		r.mu.Unlock()
		var e error
		for attempt := 0; attempt < 3; attempt++ {
			last := int64(-1)
			progress := func(done int64) {
				r.mu.Lock()
				defer r.mu.Unlock()
				if j.run != generation {
					return
				}
				j.Done = done
				r.peerWake.mu.Lock()
				r.peerWake.progress++
				r.peerWake.mu.Unlock()
				pct := done * 100 / max(int64(1), j.Size)
				if pct/25 != last {
					last = pct / 25
					r.event("info", fmt.Sprintf("%s · %d%%", j.Path, pct))
				}
			}
			if r.Folder != "" {
				e = r.receiveShared(ctx, j, peers, progress)
			} else {
				e = r.assemble(ctx, j.n, peers, progress)
			}
			if e == nil || ctx.Err() != nil || errors.Is(e, errCheckoutChanged) {
				break
			}
			if attempt < 2 {
				r.event("waiting", fmt.Sprintf("%s · retry %d: %v", j.Path, attempt+1, e))
				select {
				case <-time.After(time.Second << attempt):
				case <-ctx.Done():
					return
				}
			}
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if ctx.Err() != nil || j.run != generation || r.jobs[j.Path] != j {
			return
		}
		if e != nil {
			j.State = "Failed"
			j.Error = e.Error()
			r.peerWake.fail(r.target, e)
			r.event("error", j.Path+": "+e.Error())
			return
		}
		j.State = "Complete"
		r.event("done", "Verified "+j.Path)
		if e = r.finishLocked(); e != nil {
			r.peerWake.fail(r.target, e)
			r.event("error", e.Error())
		}
	}()
}
