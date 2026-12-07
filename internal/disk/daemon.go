package disk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func (r *Repo) Transfer() error {
	done, err := lock(r.State, "metadata.lock", true)
	if err != nil {
		return err
	}
	defer done()
	p, err := r.Payloads()
	if err != nil {
		return err
	}
	return r.queue(p, true)
}
func (r *Repo) Status() (string, error) {
	dir, err := registry()
	if err != nil {
		return "", err
	}
	running := "stopped"
	release, e := lock(dir, "daemon.lock", false)
	if e == nil {
		release()
	} else if errors.Is(e, syscall.EWOULDBLOCK) {
		running = "running"
	} else {
		return "", e
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Repository %s\nDevice %s\nBranch %s\nHistory %s\nBlob MIME %s\nStage copies %t\nWorker %s\n", r.Root, r.Device, r.Branch, r.History, r.MIME, r.Stage, running)
	if r.hasHead() {
		id, e := r.value("rev-parse", "--short", "HEAD")
		if e != nil {
			return "", e
		}
		fmt.Fprintln(&out, "Commit", id)
	}
	for _, p := range r.PeerNames() {
		fmt.Fprintf(&out, "Peer %s  %s\n", p, r.Peers[p])
	}
	if raw, e := os.ReadFile(filepath.Join(r.State, "last-sync")); e == nil {
		fields, e := decode(raw)
		if e != nil || len(fields) != 1 {
			return "", errors.New("invalid sync status")
		}
		if fields[0] != "" {
			fmt.Fprintln(&out, "Last sync", fields[0])
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return "", e
	}
	if err = r.checkMerge(); err != nil {
		fmt.Fprintln(&out, err)
	}
	jobs, err := r.Jobs()
	if err != nil {
		return "", err
	}
	out.WriteString(jobs)
	entries, e := os.ReadDir(filepath.Join(r.State, "incoming"))
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return "", e
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".info")
		if !ok {
			continue
		}
		part := filepath.Join(r.State, "incoming", id)
		raw, e := os.ReadFile(part + ".info")
		if e != nil {
			return "", e
		}
		f, e := decode(raw)
		if e != nil || len(f) != 4 {
			return "", errors.New("invalid incoming transfer record")
		}
		count := f[2]
		if f[3] != "complete" {
			count = "0"
			if st, e := os.Stat(part); e == nil {
				count = number(st.Size())
			} else if !errors.Is(e, os.ErrNotExist) {
				return "", e
			}
		}
		fmt.Fprintf(&out, "Incoming %q %s %s/%s bytes sha256=%s attempt=%s\n", f[0], f[3], count, f[2], f[1], id)
	}
	return strings.TrimSpace(out.String()), nil
}
func Daemon(ctx context.Context, w io.Writer, interval time.Duration) error {
	dir, err := registry()
	if err != nil {
		return err
	}
	release, err := lock(dir, "daemon.lock", false)
	if err != nil {
		return fmt.Errorf("cannot start worker: %w", err)
	}
	defer release()
	fmt.Fprintln(w, "muh-disk worker running")
	for {
		repos, err := Repos()
		if err != nil {
			return err
		}
		for _, path := range repos {
			if ctx.Err() != nil {
				return nil
			}
			r, e := Open(path)
			if e == nil {
				e = r.work(ctx)
			}
			if ctx.Err() != nil {
				return nil
			}
			if e != nil {
				fmt.Fprintln(os.Stderr, path, e)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}
