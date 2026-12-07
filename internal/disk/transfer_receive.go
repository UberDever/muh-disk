package disk

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

// Receive handles one bounded request. The receiver's durable file length is
// authoritative after an interrupted request, including a lost acknowledgement.
func Receive(arg string, input io.Reader, output io.Writer) error {
	return receive(context.Background(), arg, input, output)
}

func receive(ctx context.Context, arg string, input io.Reader, output io.Writer) error {
	if len(arg) > 65536 {
		return errors.New("request too large")
	}
	raw, e := base64.RawURLEncoding.DecodeString(arg)
	if e != nil {
		return e
	}
	f, e := decode(raw)
	if e != nil || len(f) != 7 || !filepath.IsAbs(f[0]) || !safePath(f[1]) {
		return errors.New("invalid delivery request")
	}
	attempt, e := hex.DecodeString(f[4])
	if e != nil || len(attempt) != 16 {
		return errors.New("invalid attempt")
	}
	size, e := strconv.ParseInt(f[3], 10, 64)
	if e != nil || size < 0 {
		return errors.New("invalid size")
	}
	offset, e := strconv.ParseInt(f[6], 10, 64)
	if e != nil || offset < 0 || offset > size {
		return errors.New("invalid offset")
	}
	op := f[5]
	if op != "probe" && op != "chunk" {
		return errors.New("invalid operation")
	}
	var data []byte
	if op == "chunk" {
		data, e = readLimited(input, min(transferChunk, size-offset))
		if e != nil {
			return e
		}
		if len(data) == 0 && offset < size {
			return errors.New("empty chunk")
		}
	}
	r, e := Open(f[0])
	if e != nil {
		return e
	}
	selected, e := filepath.EvalSymlinks(f[0])
	if e != nil {
		return e
	}
	if selected != r.Root {
		return errors.New("receiver must identify the enrolled repository root")
	}
	p := Payload{f[1], f[2], size}
	// Serialize only this receiver's local processing, never network I/O.
	release, e := transferLock(ctx, r.State, "metadata.lock")
	if e != nil {
		return e
	}
	state, n, e := r.acceptChunk(ctx, p, f[4], op, offset, data)
	release()
	if e != nil {
		return e
	}
	_, e = output.Write(encode(state, number(n)))
	return e
}
func (r *Repo) acceptChunk(ctx context.Context, p Payload, attempt, op string, offset int64, data []byte) (string, int64, error) {
	tracked, e := r.Payload(p.Path)
	if e != nil {
		return "", 0, e
	}
	if tracked != p {
		return "", 0, errors.New("receiver tracks a different payload")
	}
	dir := filepath.Join(r.State, "incoming")
	id := deliveryID(p.Path, p.Hash, attempt)
	path := filepath.Join(dir, id)
	record := func(state string) []byte { return encode(p.Path, p.Hash, number(p.Size), state) }
	receipt := func(state string) error { return writeRecordIfChanged(dir, id+".info", record(state)) }
	// Inspect on the initial probe and again during publication. Avoid hashing
	// a previous multi-gigabyte destination once per incoming chunk.
	if op == "probe" {
		existing, err := regular(r.Root, p.Path)
		if err == nil {
			defer existing.Close()
			digest, count, err := fileDigest(ctx, existing)
			if err != nil {
				return "", 0, err
			}
			if digest == p.Hash && count == p.Size {
				if e = r.setBaseline(p); e != nil {
					return "", 0, e
				}
				return "complete", p.Size, receipt("complete")
			}
			if err = r.matchBaseline(Payload{p.Path, digest, count}); err != nil {
				return "", 0, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", 0, err
		}
		// Older receivers could complete a probe from the worktree and leave
		// an unrelated partial behind. Reverification starts that repair at zero.
		if recordMatches(dir, id+".info", record("complete")) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", 0, err
			}
		}
	}
	if _, e = os.Stat(path + ".info"); errors.Is(e, os.ErrNotExist) || op == "probe" {
		if e = receipt("in-progress"); e != nil {
			return "", 0, e
		}
	} else if e != nil {
		return "", 0, e
	}
	partial, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return "", 0, e
	}
	defer partial.Close()
	st, e := partial.Stat()
	if e != nil {
		return "", 0, e
	}
	n := st.Size()
	if n > p.Size {
		return "", 0, errors.New("partial exceeds expected size; retry transfer")
	}
	if op == "chunk" {
		if n != offset {
			return "", 0, fmt.Errorf("offset mismatch: receiver has %d bytes", n)
		}
		if _, e = partial.WriteAt(data, n); e != nil {
			return "", 0, e
		}
		if e = partial.Sync(); e != nil {
			return "", 0, e
		}
		n += int64(len(data))
	}
	if n != p.Size || op == "probe" && n == 0 {
		return "partial", n, nil
	}
	if e = r.publishPartial(ctx, partial, p); e != nil {
		return "", 0, e
	}
	if e = os.Remove(path); e != nil {
		return "", 0, e
	}
	if e = r.setBaseline(p); e != nil {
		return "", 0, e
	}
	return "complete", n, receipt("complete")
}

// Git state may live on a different filesystem. Verify while copying to a
// private, exclusive file alongside the destination and atomically link it in.
func (r *Repo) publishPartial(ctx context.Context, src *os.File, p Payload) error {
	if e := checkParents(r.Root, p.Path); e != nil {
		return e
	}
	root, e := os.OpenRoot(r.Root)
	if e != nil {
		return e
	}
	defer root.Close()
	parent := filepath.Dir(p.Path)
	if e = root.MkdirAll(parent, 0755); e != nil {
		return e
	}
	dir, e := root.OpenRoot(parent)
	if e != nil {
		return e
	}
	defer dir.Close()
	name := ".muh-disk-part-" + token()
	dst, e := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer dir.Remove(name)
	h := sha256.New()
	n, e := io.Copy(io.MultiWriter(dst, h), transferReader{ctx, src})
	if e == nil && (n != p.Size || hex.EncodeToString(h.Sum(nil)) != p.Hash) {
		e = fmt.Errorf("%q failed SHA-256 or size verification; retry with a fresh attempt", p.Path)
	}
	if e == nil {
		e = dst.Sync()
	}
	closeErr := dst.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	base := filepath.Base(p.Path)
	err := installDelivery(dir, name, base)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	existing, err := regular(r.Root, p.Path)
	if err != nil {
		return err
	}
	defer existing.Close()
	digest, count, err := fileDigest(ctx, existing)
	if err != nil {
		return err
	}
	if digest == p.Hash && count == p.Size {
		return nil
	}
	if err = r.matchBaseline(Payload{p.Path, digest, count}); err != nil {
		return err
	}
	// Capture the old name before replacement. Recheck the captured file
	// in case an editor replaced it while we verified the previous receipt.
	backup := ".muh-disk-part-" + token()
	if err = dir.Rename(base, backup); err != nil {
		return err
	}
	captured, err := regular(r.Root, filepath.Join(parent, backup))
	if err == nil {
		var got string
		got, _, err = fileDigest(ctx, captured)
		captured.Close()
		if err == nil && got != digest {
			err = errors.New("destination changed during publication")
		}
	}
	if err == nil {
		err = installDelivery(dir, name, base)
	}
	if err != nil {
		if restore := installDelivery(dir, backup, base); restore != nil {
			return fmt.Errorf("%w; retained previous file at %s: %v", err, filepath.Join(parent, backup), restore)
		}
		dir.Remove(backup)
		return err
	}
	return dir.Remove(backup)
}

type transferReader struct {
	ctx context.Context
	src io.Reader
}

func (r transferReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(b)
}

func fileDigest(ctx context.Context, f *os.File) (string, int64, error) {
	h := sha256.New()
	n, e := io.Copy(h, transferReader{ctx, f})
	return hex.EncodeToString(h.Sum(nil)), n, e
}
func (r *Repo) matchBaseline(current Payload) error {
	recorded, e := r.baseline(current.Path)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if recorded != current {
		return errors.New("destination contains unrelated or locally edited bytes")
	}
	return nil
}
