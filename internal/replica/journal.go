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
const fullLimit = 2000
const recentLimit = 200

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

// Display returns the same short message and visibility as Recent events.
func (e Event) Display(full bool) (string, bool) {
	if full {
		return e.Message, true
	}
	if !e.isRecent() {
		return "", false
	}
	if e.Summary != "" {
		return e.Summary, true
	}
	return e.Message, true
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
	streams map[string]*logStream
	err     error
}

type logStream struct {
	dir  string
	file *os.File
	size int64
	err  error
}

func (d *diskLogs) stream(repo string) *logStream {
	if stream := d.streams[repo]; stream != nil {
		return stream
	}
	key := "app"
	if repo != "" {
		key = "repo-" + digest([]byte(repo))
	}
	stream := &logStream{dir: filepath.Join(d.dir, key)}
	d.streams[repo] = stream
	return stream
}

func (j *Journal) StartDisk(dir string) error {
	j.lifecycle.Lock()
	defer j.lifecycle.Unlock()
	j.mu.Lock()
	open := j.disk != nil
	j.mu.Unlock()
	if open {
		return nil
	}

	target := filepath.Join(dir, "scoped")
	if err := splitLegacyLogs(dir, target); err != nil {
		return err
	}
	d := &diskLogs{dir: target, streams: make(map[string]*logStream), wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.disk = d
	for _, h := range j.histories {
		for _, e := range h.events[len(h.events)-h.unsaved:] {
			d.add(e)
		}
		h.unsaved = 0
	}
	go d.run()
	return nil
}

// Publish all histories together. If conversion stops before the rename,
// the next launch can start again from the original segments.
func splitLegacyLogs(dir, target string) error {
	if st, err := os.Stat(target); err == nil {
		if !st.IsDir() {
			return fmt.Errorf("invalid log directory %s", target)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, ".split-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	d := &diskLogs{dir: tmp, streams: make(map[string]*logStream)}
	clean := true
	var originals []string
	for i := logSegments - 1; i >= 0; i-- {
		path := filepath.Join(dir, logName(i))
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return errors.Join(err, d.closeStreams())
		}
		originals = append(originals, path)
		for line := range bytes.Lines(b) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var e Event
			if json.Unmarshal(line, &e) != nil {
				clean = false
				continue
			}
			d.stream(e.Repo).write(line)
		}
	}
	if err := d.closeStreams(); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		return err
	}
	// Keep originals for recovery if an old write was interrupted.
	if clean {
		for _, path := range originals {
			_ = os.Remove(path)
		}
	}
	return nil
}

// RestoreHistory runs when the log window becomes available. A cold job only
// appends to disk. Decode newest first and stop when both views are full.
func (j *Journal) RestoreHistory(repo string) error {
	j.mu.Lock()
	d := j.disk
	j.mu.Unlock()
	if d == nil {
		return errors.New("device logs are not open")
	}
	segments, err := d.snapshot(repo)
	if err != nil {
		return err
	}
	var all, recent []Event
	for _, b := range segments {
		for lines := bytes.TrimSuffix(b, []byte{'\n'}); len(lines) > 0 && (len(all) < fullLimit || len(recent) < recentLimit); {
			at := bytes.LastIndexByte(lines, '\n')
			line := lines[at+1:]
			lines = lines[:max(0, at)]
			var e Event
			if json.Unmarshal(line, &e) != nil || e.Repo != repo {
				continue
			}
			if len(all) < fullLimit {
				all = append(all, e)
			}
			if len(recent) < recentLimit && e.isRecent() {
				recent = append(recent, e)
			}
		}
	}
	slices.Reverse(all)
	slices.Reverse(recent)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.disk == d {
		h := j.historyLocked(repo)
		h.events = appendLiveEvents(all, h.events, fullLimit)
		h.recent = appendLiveEvents(recent, h.recent, recentLimit)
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

func logName(i int) string {
	if i == 0 {
		return "current.log"
	}
	return fmt.Sprintf("previous-%d.log", i)
}

func (d *logStream) open() error {
	if err := os.MkdirAll(d.dir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(d.dir, logName(0)), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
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

func (d *logStream) rotate() error {
	if err := d.file.Close(); err != nil {
		return err
	}
	d.file = nil
	for i := logSegments - 1; i > 0; i-- {
		err := os.Rename(filepath.Join(d.dir, logName(i-1)), filepath.Join(d.dir, logName(i)))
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
	for _, e := range events {
		stream := d.stream(e.Repo)
		line, err := json.Marshal(e)
		if err != nil {
			stream.err = err
			continue
		}
		stream.write(line)
	}
}

func (s *logStream) write(line []byte) {
	if s.err != nil {
		return
	}
	if s.file == nil {
		s.err = s.open()
	}
	if s.err == nil && s.size > 0 && s.size+int64(len(line))+1 > logSegmentSize {
		s.err = s.rotate()
	}
	if s.err == nil {
		n, err := s.file.Write(append(line, '\n'))
		s.size += int64(n)
		s.err = err
	}
}

func (d *diskLogs) closeStreams() error {
	var err error
	for _, stream := range d.streams {
		if stream.file != nil {
			err = errors.Join(err, stream.file.Close())
		}
		err = errors.Join(err, stream.err)
	}
	return err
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
			d.err = d.closeStreams()
			d.fileMu.Unlock()
			return
		}
	}
}

func (j *Journal) CloseDisk() error {
	j.lifecycle.Lock()
	defer j.lifecycle.Unlock()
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

func (d *diskLogs) snapshot(repo string) ([][]byte, error) {
	d.fileMu.Lock()
	defer d.fileMu.Unlock()
	d.flushLocked()
	stream := d.stream(repo)
	if stream.err != nil {
		return nil, stream.err
	}
	segments := make([][]byte, logSegments)
	for i := range segments {
		b, err := os.ReadFile(filepath.Join(stream.dir, logName(i)))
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

func (j *Journal) ExportLogs(w io.Writer, repo string, diagnostics ...[]byte) error {
	j.mu.Lock()
	d := j.disk
	j.mu.Unlock()
	if d == nil {
		return errors.New("device logs are not open")
	}
	segments, err := d.snapshot(repo)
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
		entry, err := z.Create(logName(i))
		if err != nil {
			return err
		}
		if _, err = io.Copy(entry, bytes.NewReader(segments[i])); err != nil {
			return err
		}
	}
	return z.Close()
}
