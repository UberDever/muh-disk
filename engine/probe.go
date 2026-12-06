// Package engine exercises the mounted filesystem. Peers are local fixtures.
package engine

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// These are independent, Git-generated snapshots of one two-commit history.
//
//go:embed testdata/*.zip
var fixtures embed.FS

func snapshot(stage string) (map[string][]byte, error) {
	raw, e := fixtures.ReadFile("testdata/" + stage + ".zip")
	if e != nil {
		return nil, e
	}
	z, e := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if e != nil {
		return nil, e
	}
	files := make(map[string][]byte)
	for _, f := range z.File {
		reader, e := f.Open()
		if e != nil {
			return nil, e
		}
		b, e := io.ReadAll(reader)
		reader.Close()
		if e != nil {
			return nil, e
		}
		files[f.Name] = b
	}
	return files, nil
}

func media() []byte {
	im := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 96; x++ {
			im.SetRGBA(x, y, color.RGBA{uint8(x * 3), uint8(y * 5), uint8(x * y), 255})
		}
	}
	var b bytes.Buffer
	if e := png.Encode(&b, im); e != nil {
		panic(e)
	}
	return b.Bytes()
}

func put(r *os.Root, p string, b []byte, exclusive bool) error {
	if e := r.MkdirAll(filepath.Dir(p), 0755); e != nil {
		return e
	}
	flags := os.O_RDWR | os.O_CREATE
	if exclusive {
		flags |= os.O_EXCL
	} else {
		flags |= os.O_TRUNC
	}
	f, e := r.OpenFile(p, flags, 0644)
	if e != nil {
		return e
	}
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	return errors.Join(e, f.Close())
}
func match(r *os.Root, p string, want []byte) error {
	got, e := r.ReadFile(p)
	if e != nil {
		return e
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s differs (%d bytes, SHA-256 %x)", p, len(got), sha256.Sum256(got))
	}
	return nil
}
func seed(r *os.Root, peer, stage string) error {
	files, e := snapshot(stage)
	if e != nil {
		return e
	}
	for p, b := range files {
		if e = put(r, peer+"/"+p, b, true); e != nil {
			return e
		}
	}
	return nil
}
func validate(r *os.Root, peer, stage string) error {
	files, e := snapshot(stage)
	if e != nil {
		return e
	}
	for p, b := range files {
		if e = match(r, peer+"/"+p, b); e != nil {
			return e
		}
	}
	return nil
}

const (
	state    = "receiver/.git/muh-disk/"
	partial  = state + "photo.part"
	idx      = "receiver/.git/index"
	lock     = idx + ".lock"
	ref      = "receiver/.git/refs/heads/main"
	photo    = "receiver/photo.png"
	peers    = "sender → receiver\n"
	pending  = "photo.png pending\n"
	complete = "photo.png complete\n"
	marker   = "muh-disk-storage-probe/v1\n"
)

func newRun(base string) (*os.Root, string, error) {
	if e := os.MkdirAll(base, 0755); e != nil {
		return nil, "", e
	}
	var id [6]byte
	if _, e := rand.Read(id[:]); e != nil {
		return nil, "", e
	}
	name := fmt.Sprintf("run-%s-%x", time.Now().UTC().Format("20060102T150405.000000000Z"), id)
	path := filepath.Join(base, name)
	if e := os.Mkdir(path, 0755); e != nil {
		return nil, "", e
	}
	r, e := os.OpenRoot(path)
	if e != nil {
		return nil, path, e
	}
	if e = put(r, "format", []byte(marker), true); e != nil {
		r.Close()
		return nil, path, e
	}
	return r, path, nil
}

func latest(base string) (*os.Root, string, error) {
	entries, e := os.ReadDir(base)
	if e != nil {
		return nil, "", e
	}
	for i := len(entries) - 1; i >= 0; i-- {
		f := entries[i]
		if !f.IsDir() || !strings.HasPrefix(f.Name(), "run-") {
			continue
		}
		path := filepath.Join(base, f.Name())
		r, e := os.OpenRoot(path)
		if e != nil {
			return nil, path, e
		}
		if match(r, "format", []byte(marker)) == nil {
			return r, path, nil
		}
		r.Close()
	}
	return nil, "", errors.New("no test run here yet")
}

// takeLock uses independent open-file descriptions. Keep the winning file in
// place until both writers finish so the loser must actually observe EEXIST.
func takeLock(r *os.Root) error {
	start := make(chan struct{})
	ends := make(chan error, 2)
	const p = "receiver/.git/index.lock"
	for i := 0; i < 2; i++ {
		go func() { <-start; ends <- put(r, p, []byte("writer"), true) }()
	}
	close(start)
	a, b := <-ends, <-ends
	if !(a == nil && errors.Is(b, os.ErrExist) || b == nil && errors.Is(a, os.ErrExist)) {
		return fmt.Errorf("exclusive-create results: %v / %v", a, b)
	}
	return r.Remove(p)
}

func atomicReaders(r *os.Root) error {
	const p = "receiver/.git/probe-index"
	a := bytes.Repeat([]byte{0x17}, 32768)
	b := bytes.Repeat([]byte{0xe2}, 32768)
	if e := put(r, p, a, true); e != nil {
		return e
	}
	stop := make(chan struct{})
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		first := true
		for {
			data, e := r.ReadFile(p)
			if first {
				close(ready)
				first = false
			}
			if e != nil {
				done <- e
				return
			}
			if !bytes.Equal(data, a) && !bytes.Equal(data, b) {
				done <- errors.New("reader observed partial or mixed content")
				return
			}
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
		}
	}()
	<-ready
	var e error
	for i := 0; i < 64; i++ {
		v := b
		if i%2 != 0 {
			v = a
		}
		if e = put(r, p+".lock", v, true); e != nil {
			break
		}
		if e = r.Rename(p+".lock", p); e != nil {
			break
		}
	}
	close(stop)
	readerErr := <-done
	if e = errors.Join(e, readerErr); e != nil {
		return e
	}
	return r.Remove(p)
}

// The same no-clobber primitives used by the prototype. Never emulate this
// with Stat followed by Rename, which could replace another writer's file.
func publish(r *os.Root, from, to string) error {
	d, e := r.Open(".")
	if e != nil {
		return e
	}
	defer d.Close()
	fd := int(d.Fd())
	e = unix.Renameat2(fd, from, fd, to, unix.RENAME_NOREPLACE)
	if errors.Is(e, unix.ENOSYS) || errors.Is(e, unix.EOPNOTSUPP) || errors.Is(e, unix.EINVAL) {
		if e = r.Link(from, to); e == nil {
			e = r.Remove(from)
		}
	}
	return e
}
func collision(r *os.Root) error {
	const out = "receiver/conflict.png"
	start := make(chan struct{})
	type result struct {
		i int
		e error
	}
	ch := make(chan result, 2)
	data := [][]byte{[]byte("editor's original"), media()}
	for i, b := range data {
		if e := put(r, fmt.Sprintf("receiver/candidate-%d", i), b, true); e != nil {
			return e
		}
	}
	for i := range data {
		go func() { <-start; ch <- result{i, publish(r, fmt.Sprintf("receiver/candidate-%d", i), out)} }()
	}
	close(start)
	win, lose := <-ch, <-ch
	if win.e != nil {
		win, lose = lose, win
	}
	if win.e != nil || !errors.Is(lose.e, os.ErrExist) {
		return fmt.Errorf("no-replace race: %v / %v", win.e, lose.e)
	}
	if e := match(r, out, data[win.i]); e != nil {
		return e
	}
	return match(r, fmt.Sprintf("receiver/candidate-%d", lose.i), data[lose.i])
}

func prepare(r *os.Root) error {
	if e := seed(r, "sender", "after"); e != nil {
		return e
	}
	if e := seed(r, "receiver", "before"); e != nil {
		return e
	}
	if e := put(r, "sender/photo.png", media(), true); e != nil {
		return e
	}
	if e := put(r, state+"peers", []byte(peers), true); e != nil {
		return e
	}
	return put(r, state+"job", []byte(pending), true)
}
func stage(r *os.Root) error {
	after, e := snapshot("after")
	if e != nil {
		return e
	}
	for p, want := range after {
		if !strings.HasPrefix(p, ".git/objects/") {
			continue
		}
		data, e := r.ReadFile("sender/" + p)
		if e != nil {
			return e
		}
		if !bytes.Equal(data, want) {
			return fmt.Errorf("bad sender object %s", p)
		}
		p = "receiver/" + p
		if e = put(r, p, data, true); errors.Is(e, os.ErrExist) {
			e = match(r, p, want)
		}
		if e != nil {
			return e
		}
	}
	index, e := r.ReadFile("sender/.git/index")
	if e != nil {
		return e
	}
	if e = put(r, lock, index, true); e != nil {
		return e
	}
	payload, e := r.ReadFile("sender/photo.png")
	if e != nil {
		return e
	}
	return put(r, partial, payload[:len(payload)/2], true)
}
func finish(r *os.Root) error {
	// Every step targets this run's mock receiver. Snapshot checks make replay
	// after a second interruption safe and expose unexpected user edits.
	before, e := snapshot("before")
	if e != nil {
		return e
	}
	after, e := snapshot("after")
	if e != nil {
		return e
	}
	for _, p := range []string{"note.txt", ".git/index", ".git/refs/heads/main"} {
		dest := "receiver/" + p
		if match(r, dest, after[p]) == nil {
			continue
		}
		if e = match(r, dest, before[p]); e != nil {
			return e
		}
		temp := dest + ".lock"
		if p != ".git/index" {
			if e = put(r, temp, after[p], true); e != nil && !errors.Is(e, os.ErrExist) {
				return e
			}
		}
		if e = match(r, temp, after[p]); e != nil {
			return e
		}
		if e = r.Rename(temp, dest); e != nil {
			return e
		}
	}
	payload, e := r.ReadFile("sender/photo.png")
	if e != nil {
		return e
	}
	if !bytes.Equal(payload, media()) {
		return errors.New("sender photo changed")
	}
	if e = match(r, photo, payload); errors.Is(e, os.ErrNotExist) {
		prefix, e := r.ReadFile(partial)
		if e != nil {
			return e
		}
		if len(prefix) < len(payload)/2 || !bytes.HasPrefix(payload, prefix) {
			return errors.New("saved media prefix is damaged")
		}
		f, e := r.OpenFile(partial, os.O_WRONLY, 0)
		if e != nil {
			return e
		}
		if _, e = f.WriteAt(payload[len(prefix):], int64(len(prefix))); e == nil {
			e = f.Sync()
		}
		if e = errors.Join(e, f.Close()); e != nil {
			return e
		}
		if e = match(r, partial, payload); e != nil {
			return e
		}
		if e = publish(r, partial, photo); e != nil {
			return e
		}
	} else if e != nil {
		return e
	}
	if e = put(r, state+"job.next", []byte(complete), false); e != nil {
		return e
	}
	return r.Rename(state+"job.next", state+"job")
}

func verify(r *os.Root) error {
	for _, peer := range []string{"sender", "receiver"} {
		if e := validate(r, peer, "after"); e != nil {
			return e
		}
	}
	for _, p := range []string{"sender/photo.png", photo} {
		if e := match(r, p, media()); e != nil {
			return e
		}
	}
	if e := match(r, state+"peers", []byte(peers)); e != nil {
		return e
	}
	return match(r, state+"job", []byte(complete))
}

type Report struct {
	Path  string
	Lines []string
}

func (r Report) String() string { return strings.Join(r.Lines, "\n") + "\n" + r.Path }
func (r *Report) check(label string, e error) bool {
	if e != nil {
		r.Lines = append(r.Lines, "FAIL · "+label+" · "+e.Error())
		return false
	}
	r.Lines = append(r.Lines, "PASS · "+label)
	return true
}

// The app's metadata flock is distinct from Git's exclusive index lock.
func flockInfo(r *os.Root) string {
	f, err := r.OpenFile(state+"metadata.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return "INFO · metadata flock: " + err.Error()
	}
	defer f.Close()
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return "INFO · metadata flock unavailable: " + err.Error()
	}
	return "INFO · metadata flock supported"
}

func Run(base string, interrupt bool) (Report, bool) {
	root, path, e := newRun(base)
	report := Report{Path: path}
	if e != nil {
		report.check("Create run in "+base, e)
		return report, false
	}
	defer root.Close()
	if !report.check("Create two mock repositories", prepare(root)) {
		return report, false
	}
	if !interrupt {
		report.Lines = append(report.Lines, flockInfo(root))
		report.check("Exclusive index lock", takeLock(root))
		report.check("Atomic replacement under concurrent reads", atomicReaders(root))
		report.check("Two writers delivering to the same name", collision(root))
	}
	if !report.check("Stage Git index and half a photo", stage(root)) {
		return report, false
	}
	if interrupt {
		if !report.check("Save interruption checkpoint", put(root, "interrupted", []byte(marker), true)) {
			return report, false
		}
		return report, true
	}
	if report.check("Publish commit and deliver photo", finish(root)) {
		report.check("Verify Git snapshots, peers, job and photo", verify(root))
	}
	if e = put(root, "report.txt", []byte(report.String()), true); e != nil {
		report.check("Save report", e)
	}
	return report, false
}

func Recover(base string) Report {
	root, path, e := latest(base)
	report := Report{Path: path}
	if e != nil {
		report.check("Find last run in "+base, e)
		return report
	}
	defer root.Close()
	if _, e = root.Stat("interrupted"); e == nil {
		if !report.check("Read interruption checkpoint", match(root, "interrupted", []byte(marker))) {
			return report
		}
		if _, started := root.Stat("recovery-started"); errors.Is(started, os.ErrNotExist) {
			if !report.check("Original receiver commit and index survived", validate(root, "receiver", "before")) {
				return report
			}
			payload := media()
			if !report.check("Half-written photo survived", match(root, partial, payload[:len(payload)/2])) {
				return report
			}
			after, err := snapshot("after")
			if err == nil {
				err = match(root, lock, after[".git/index"])
			}
			if !report.check("Staged Git index survived", err) {
				return report
			}
			if !report.check("Begin restartable recovery", put(root, "recovery-started", []byte(marker), true)) {
				return report
			}
		} else if started != nil {
			report.check("Read recovery state", started)
			return report
		}
		if !report.check("Recover staged update", finish(root)) {
			return report
		}
		if !report.check("Verify recovered Git history, peers, job and media", verify(root)) {
			return report
		}
		if !report.check("Close checkpoint", root.Remove("interrupted")) {
			return report
		}
	} else if errors.Is(e, os.ErrNotExist) {
		report.check("Reopen Git history, peers, job and media", verify(root))
	} else {
		report.check("Read checkpoint", e)
	}
	if e = put(root, "reopen.txt", []byte(report.String()), false); e != nil {
		report.check("Save report", e)
	}
	return report
}
