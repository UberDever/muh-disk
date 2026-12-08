package replica

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

const logSegmentSize = 1 << 20
const logSegments = 4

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
	for _, e := range j.events {
		d.add(e)
	}
	go d.run()
	return nil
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
func (j *Journal) ExportLogs(w io.Writer) error {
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
