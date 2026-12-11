package replica

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const logSegmentSize = 1 << 20
const logSegments = 4

// Keep one event with its complete diagnostic for Full log and export.
// The compact view can name a failed connection without the nested HTTP error.
func (j *Journal) AddError(repo string, err error) {
	e := Event{At: time.Now(), Repo: repo, Level: "error", Message: err.Error()}
	var request *url.Error
	if errors.As(err, &request) {
		if u, parseErr := url.Parse(request.URL); parseErr == nil && u.Host != "" {
			var networkError net.Error
			switch {
			case errors.As(request.Err, &networkError) && networkError.Timeout():
				e.Summary = "Connection to " + u.Host + " timed out"
			case errors.Is(request.Err, syscall.ECONNREFUSED):
				e.Summary = "Connection refused by " + u.Host
			default:
				e.Summary = "Peer request failed · " + u.Host
			}
		}
	}
	j.record(e)
}

func (e Event) isRecent() bool {
	if e.Level == "result" || e.Level == "warning" || e.Level == "error" {
		return true
	}
	// Older releases used the same levels for results and diagnostics.
	if e.Level != "info" && e.Level != "done" && e.Level != "waiting" {
		return false
	}
	if strings.HasPrefix(e.Message, "Scheduled sync · ") && strings.Contains(e.Message, " · window ") {
		return true
	}
	if strings.HasPrefix(e.Message, "Staged ") && strings.HasSuffix(e.Message, " file changes") {
		return true
	}
	for _, prefix := range []string{"Serving Git HEAD ", "Committed ", "Git sync complete ·", "Blob sync complete ·",
		"Paired ", "Removed peer ", "Garbage collection ·", "Archived ", "Scheduled sync · exchanged with",
		"Scheduled sync · no peers reached", "Saved ", "Resolved Git conflict"} {
		if strings.HasPrefix(e.Message, prefix) {
			return true
		}
	}
	return false
}

// The producer only appends in memory. A single writer owns rotation.
// Export takes a snapshot before it writes to a potentially slow Android provider.
type diskLogs struct {
	dir     string
	wake    chan struct{}
	stop    chan struct{}
	done    chan struct{}
	queueMu sync.Mutex
	pending []Event
	fileMu  sync.Mutex
	file    *os.File
	size    int64
	err     error
}

func (j *Journal) StartDisk(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.disk != nil {
		return nil
	}
	d := &diskLogs{dir: dir, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	if err := d.open(); err != nil {
		return err
	}
	j.disk = d
	for _, e := range j.events[len(j.events)-j.unsaved:] {
		d.add(e)
	}
	j.unsaved = 0
	go d.run()
	return nil
}

// RestoreHistory runs when the log window becomes available. A cold job only
// appends to disk. Read newest first and stop as soon as both views are full.
func (j *Journal) RestoreHistory() error {
	j.mu.Lock()
	d := j.disk
	j.mu.Unlock()
	if d == nil {
		return errors.New("device logs are not open")
	}
	d.fileMu.Lock()
	defer d.fileMu.Unlock()
	d.flushLocked()
	if d.err != nil {
		return d.err
	}
	var all, recent []Event
	for i := 0; i < logSegments && (len(all) < 2000 || len(recent) < 200); i++ {
		b, err := os.ReadFile(filepath.Join(d.dir, d.name(i)))
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return err
		}
		for lines := bytes.TrimSuffix(b, []byte{'\n'}); len(lines) > 0 && (len(all) < 2000 || len(recent) < 200); {
			at := bytes.LastIndexByte(lines, '\n')
			line := lines[at+1:]
			lines = lines[:max(0, at)]
			var e Event
			if json.Unmarshal(line, &e) != nil {
				continue
			}
			if len(all) < 2000 {
				all = append(all, e)
			}
			if len(recent) < 200 && e.isRecent() {
				recent = append(recent, e)
			}
		}
	}
	slices.Reverse(all)
	slices.Reverse(recent)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.disk == d {
		j.events = appendLiveEvents(all, j.events, 2000)
		j.recent = appendLiveEvents(recent, j.recent, 200)
	}
	return nil
}

// While history loads, the UI can still read live events and workers can add
// new ones. The last event in the disk snapshot identifies the overlap.
func appendLiveEvents(history, live []Event, limit int) []Event {
	if len(history) > 0 {
		last := history[len(history)-1]
		for i := len(live) - 1; i >= 0; i-- {
			e := live[i]
			if e.At.Equal(last.At) && e.Repo == last.Repo && e.Level == last.Level && e.Message == last.Message {
				live = live[i+1:]
				break
			}
		}
	}
	all := append(history, live...)
	return all[max(0, len(all)-limit):]
}

func (d *diskLogs) add(e Event) {
	d.queueMu.Lock()
	d.pending = append(d.pending, e)
	d.queueMu.Unlock()
	select {
	case d.wake <- struct{}{}:
	default:
	}
}
func (d *diskLogs) name(i int) string {
	if i == 0 {
		return "current.log"
	}
	return fmt.Sprintf("previous-%d.log", i)
}
func (d *diskLogs) open() error {
	f, err := os.OpenFile(filepath.Join(d.dir, d.name(0)), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	d.file = f
	d.size = st.Size()
	return nil
}
func (d *diskLogs) rotate() error {
	if err := d.file.Close(); err != nil {
		return err
	}
	d.file = nil
	for i := logSegments - 1; i > 0; i-- {
		err := os.Rename(filepath.Join(d.dir, d.name(i-1)), filepath.Join(d.dir, d.name(i)))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return d.open()
}
func (d *diskLogs) flushLocked() {
	d.queueMu.Lock()
	events := d.pending
	d.pending = nil
	d.queueMu.Unlock()
	if d.err != nil {
		return
	}
	for _, e := range events {
		line, err := json.Marshal(e)
		if err == nil && d.size > 0 && d.size+int64(len(line))+1 > logSegmentSize {
			err = d.rotate()
		}
		if err == nil {
			var n int
			n, err = d.file.Write(append(line, '\n'))
			d.size += int64(n)
		}
		if err != nil {
			d.err = err
			return
		}
	}
}
func (d *diskLogs) run() {
	defer close(d.done)
	for {
		select {
		case <-d.wake:
			d.fileMu.Lock()
			d.flushLocked()
			d.fileMu.Unlock()
		case <-d.stop:
			d.fileMu.Lock()
			d.flushLocked()
			if d.file != nil {
				d.err = errors.Join(d.err, d.file.Close())
			}
			d.fileMu.Unlock()
			return
		}
	}
}
func (j *Journal) CloseDisk() error {
	j.mu.Lock()
	d := j.disk
	j.disk = nil
	j.mu.Unlock()
	if d == nil {
		return nil
	}
	close(d.stop)
	<-d.done
	return d.err
}
func (d *diskLogs) snapshot() ([][]byte, error) {
	d.fileMu.Lock()
	defer d.fileMu.Unlock()
	d.flushLocked()
	if d.err != nil {
		return nil, d.err
	}
	segments := make([][]byte, logSegments)
	for i := range segments {
		b, err := os.ReadFile(filepath.Join(d.dir, d.name(i)))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		segments[i] = b
	}
	return segments, nil
}
func (j *Journal) ExportLogs(w io.Writer, diagnostics ...[]byte) error {
	j.mu.Lock()
	d := j.disk
	j.mu.Unlock()
	if d == nil {
		return errors.New("device logs are not open")
	}
	segments, err := d.snapshot()
	if err != nil {
		return err
	}
	z := zip.NewWriter(w)
	if len(diagnostics) > 0 {
		entry, err := z.Create("diagnostics.json")
		if err != nil {
			return err
		}
		if _, err = entry.Write(diagnostics[0]); err != nil {
			return err
		}
	}
	for i := len(segments) - 1; i >= 0; i-- {
		if segments[i] == nil {
			continue
		}
		entry, err := z.Create(d.name(i))
		if err != nil {
			return err
		}
		if _, err = io.Copy(entry, bytes.NewReader(segments[i])); err != nil {
			return err
		}
	}
	return z.Close()
}
