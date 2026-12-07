package disk

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const transferChunk = 1 << 20

type delivery struct {
	Payload
	id, peer, target, attempt, state, problem string
	offset                                    int64
}

func number(n int64) string              { return strconv.FormatInt(n, 10) }
func token() string                      { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func deliveryID(fields ...string) string { return fmt.Sprintf("%x", sha256.Sum256(encode(fields...))) }
func (r *Repo) jobPath(id string) string { return filepath.Join(r.State, "jobs", id) }
func (r *Repo) saveJob(j delivery) error {
	return atomicFile(r.jobPath(j.id), encode(j.peer, j.target, j.Path, j.Hash, number(j.Size), j.attempt, j.state, number(j.offset), j.problem))
}
func (r *Repo) readJob(id string) (delivery, error) {
	var j delivery
	if _, err := hex.DecodeString(id); len(id) != 64 || err != nil {
		return j, errors.New("invalid job ID")
	}
	raw, e := os.ReadFile(r.jobPath(id))
	if e != nil {
		return j, e
	}
	f, e := decode(raw)
	if e != nil || len(f) != 9 {
		return j, errors.New("invalid job record")
	}
	size, e := strconv.ParseInt(f[4], 10, 64)
	if e != nil {
		return j, e
	}
	offset, e := strconv.ParseInt(f[7], 10, 64)
	if e != nil {
		return j, e
	}
	return delivery{Payload{f[2], f[3], size}, id, f[0], f[1], f[5], f[6], f[8], offset}, nil
}
func (r *Repo) Queue(ps []Payload) error {
	return r.queue(ps, false)
}

func (r *Repo) queue(ps []Payload, verify bool) error {
	done, e := lock(r.State, "jobs.lock", true)
	if e != nil {
		return e
	}
	defer done()
	peers := r.PeerNames()
	for _, p := range ps {
		state, problem := "unchecked", ""
		for _, peer := range peers {
			target := r.Peers[peer]
			id := deliveryID(peer, target, p.Path, p.Hash)
			marker := filepath.Join(r.State, "desired", deliveryID(peer, target, p.Path))
			last, err := os.ReadFile(marker)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			j, err := r.readJob(id)
			switch {
			case err == nil:
				if j.state == "complete" && (verify || string(last) != p.Hash) {
					j.state = "pending"
					j.problem = ""
					if string(last) != p.Hash {
						j.attempt, j.offset = token(), 0
					}
					if err = r.saveJob(j); err != nil {
						return err
					}
				}
			case errors.Is(err, os.ErrNotExist):
				if state == "unchecked" {
					state, problem, err = r.initialDeliveryState(p)
					if err != nil {
						return err
					}
				}
				if state == "" {
					break
				}
				j = delivery{Payload: p, id: id, peer: peer, target: target, attempt: token(), state: state, problem: problem}
				if err = r.saveJob(j); err != nil {
					return err
				}
			default:
				return err
			}
			if string(last) != p.Hash {
				if err = atomicFile(marker, []byte(p.Hash)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// A committed or previously verified local source remains the initiator's
// responsibility when it disappears. A remote-only pointer has no local job.
func (r *Repo) initialDeliveryState(p Payload) (state, problem string, err error) {
	source, sourceErr := r.source(context.Background(), p)
	if sourceErr == nil {
		source.Close()
		return "pending", "", nil
	}
	baseline, err := r.baseline(p.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	if baseline == p {
		return "waiting", sourceErr.Error(), nil
	}
	if errors.Is(sourceErr, os.ErrNotExist) || errors.Is(sourceErr, errSourceMismatch) {
		return "", "", nil
	}
	return "", "", sourceErr
}

func (r *Repo) jobIDs() ([]string, error) {
	es, e := os.ReadDir(filepath.Join(r.State, "jobs"))
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var ids []string
	for _, v := range es {
		if len(v.Name()) == 64 {
			ids = append(ids, v.Name())
		}
	}
	return ids, nil
}
func (r *Repo) Jobs() (string, error) {
	ids, e := r.jobIDs()
	if e != nil {
		return "", e
	}
	var out strings.Builder
	for _, id := range ids {
		line, err := r.Job(id)
		if err != nil {
			return "", err
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String(), nil
}
func (r *Repo) Job(id string) (string, error) {
	j, err := r.readJob(id)
	if err != nil {
		return "", err
	}
	line := fmt.Sprintf("%s %s %q %s %d/%d bytes sha256=%s destination=%q", id, j.peer, j.Path, j.state, j.offset, j.Size, j.Hash, j.target)
	if j.problem != "" {
		line += fmt.Sprintf(" error=%q", j.problem)
	}
	return line, nil
}
func runnable(s string) bool { return s == "pending" || s == "in-progress" || s == "waiting" }
func (r *Repo) Control(action, id string) error {
	if _, e := hex.DecodeString(id); len(id) != 64 || e != nil {
		return errors.New("invalid job ID")
	}
	done, e := lock(r.State, "jobs.lock", true)
	if e != nil {
		return e
	}
	defer done()
	j, e := r.readJob(id)
	if e != nil {
		return e
	}
	switch action {
	case "pause", "cancel":
		if j.state == "complete" {
			return errors.New("delivery is complete")
		}
		if action == "pause" {
			j.state = "paused"
		} else {
			j.state = "cancelled"
		}
	case "resume":
		if j.state == "complete" {
			return errors.New("delivery is complete")
		}
		j.state = "pending"
	case "retry":
		j.state = "pending"
		j.attempt = token()
		j.offset = 0
	default:
		return fmt.Errorf("unknown transfer action %q", action)
	}
	j.problem = ""
	return r.saveJob(j)
}
func (r *Repo) Work() error { return r.work(context.Background()) }

func (r *Repo) work(ctx context.Context) error {
	ids, e := r.jobIDs()
	if e != nil {
		return e
	}
	var failures []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, e := lock(filepath.Join(r.State, "workers"), id, false)
		if errors.Is(e, syscall.EWOULDBLOCK) {
			continue
		}
		if e != nil {
			return e
		}
		e = r.runJob(ctx, id)
		done()
		if e != nil {
			failures = append(failures, e)
		}
	}
	return errors.Join(failures...)
}
func (r *Repo) source(ctx context.Context, p Payload) (*os.File, error) {
	f, e := regular(filepath.Join(r.State, "stage"), p.Hash)
	if errors.Is(e, os.ErrNotExist) {
		f, e = regular(r.Root, p.Path)
	}
	if e != nil {
		return nil, e
	}
	if e = verifyTransfer(ctx, f, p); e != nil {
		f.Close()
		return nil, e
	}
	return f, nil
}

var errSourceMismatch = errors.New("failed size or SHA-256 verification")

func verifyTransfer(ctx context.Context, f *os.File, p Payload) error {
	digest, n, e := fileDigest(ctx, f)
	if e != nil {
		return e
	}
	if n != p.Size || digest != p.Hash {
		return fmt.Errorf("%q %w", p.Path, errSourceMismatch)
	}
	return nil
}

// A worker owns one job. Controls can change its state while a chunk is in flight.
func (r *Repo) progress(ctx context.Context, expectedAttempt string, j delivery) (bool, error) {
	done, e := transferLock(ctx, r.State, "jobs.lock")
	if e != nil {
		return false, e
	}
	defer done()
	current, e := r.readJob(j.id)
	if e != nil {
		return false, e
	}
	if current.attempt != expectedAttempt || !runnable(current.state) {
		return false, nil
	}
	return true, r.saveJob(j)
}

// A legacy receiver can discover a corrupt completed partial during its probe.
// These errors are part of the deployed receive command's SSH response.
func invalidPartial(err error) bool {
	return err != nil && (strings.HasSuffix(err.Error(), "retry with a fresh attempt") ||
		strings.HasSuffix(err.Error(), "partial exceeds expected size; retry transfer"))
}

func (r *Repo) runJob(ctx context.Context, id string) error {
	j, e := r.readJob(id)
	if e != nil || !runnable(j.state) {
		return e
	}
	var source *os.File
	defer func() {
		if source != nil {
			source.Close()
		}
	}()
	op := "probe"
	rechecking := j.offset == j.Size
	var data []byte
	for {
		off, complete, e := exchange(ctx, j, op, data)
		if e == nil && (off < 0 || off > j.Size || complete && off != j.Size || !complete && op == "chunk" && off != j.offset+int64(len(data))) {
			e = errors.New("peer reported invalid progress")
		}
		// A completed attempt has no resumable prefix. Older receivers can
		// leave a corrupt partial if they completed from a matching worktree.
		if op == "probe" && rechecking && !complete && ((e == nil && off > 0) || invalidPartial(e)) {
			rechecking = false
			previous := j.attempt
			j.attempt, j.offset = token(), 0
			if active, err := r.progress(ctx, previous, j); !active || err != nil {
				return err
			}
			continue
		}
		if e == nil {
			j.offset = off
			j.problem = ""
			j.state = "in-progress"
			if complete {
				j.state = "complete"
			}
		} else {
			j.state = "waiting"
			j.problem = e.Error()
		}
		active, saveErr := r.progress(ctx, j.attempt, j)
		if saveErr != nil {
			return saveErr
		}
		if !active || complete || e != nil {
			return nil
		}
		if source == nil {
			source, e = r.source(ctx, j.Payload)
		}
		if e == nil {
			n := min(int64(transferChunk), j.Size-j.offset)
			data = make([]byte, n)
			_, e = source.ReadAt(data, j.offset)
		}
		if e != nil {
			j.state = "waiting"
			j.problem = e.Error()
			_, e = r.progress(ctx, j.attempt, j)
			return e
		}
		op = "chunk"
	}
}

// A local peer can be busy committing while this daemon is stopping.
func transferLock(ctx context.Context, dir, name string) (func(), error) {
	if ctx.Done() == nil {
		return lock(dir, name, true)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, err := lock(dir, name, false)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func exchange(ctx context.Context, j delivery, op string, data []byte) (int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	host, path, e := Endpoint(j.target)
	if e != nil {
		return 0, false, e
	}
	arg := base64.RawURLEncoding.EncodeToString(encode(path, j.Path, j.Hash, number(j.Size), j.attempt, op, number(j.offset)))
	var out bytes.Buffer
	if host == "" {
		e = receive(ctx, arg, bytes.NewReader(data), &out)
	} else {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=6", "--", host, remoteCLI, "receive", arg)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		cmd.Stdout = &out
		cmd.Stdin = bytes.NewReader(data)
		if e = cmd.Run(); e != nil {
			e = fmt.Errorf("SSH %s: %w %s", host, e, strings.TrimSpace(stderr.String()))
		}
	}
	if e != nil {
		return 0, false, e
	}
	f, e := decode(out.Bytes())
	if e != nil || len(f) != 2 || (f[0] != "partial" && f[0] != "complete") {
		return 0, false, errors.New("invalid receiver response")
	}
	n, e := strconv.ParseInt(f[1], 10, 64)
	return n, f[0] == "complete", e
}
