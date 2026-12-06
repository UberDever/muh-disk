package disk

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	sexpr "github.com/UberDever/muh-sexpr"
)

func encode(fields ...string) []byte {
	var b bytes.Buffer
	e := sexpr.NewEncoder(&b)
	e.BeginGroupWithSigil('r')
	for _, s := range fields {
		e.Chunk([]byte(s))
	}
	e.EndGroup()
	if err := e.Finish(); err != nil {
		panic(err)
	} // bytes.Buffer cannot fail.
	return append(b.Bytes(), '\n')
}
func decode(raw []byte) ([]string, error) {
	elems, err := sexpr.Parse(raw)
	if err != nil {
		return nil, err
	}
	if len(elems) != 1 || elems[0].Kind() != sexpr.ElementKindGroup {
		return nil, errors.New("expected a single record")
	}
	var fields []string
	for _, c := range elems[0].Children() {
		if c.Kind() != sexpr.ElementKindChunk {
			return nil, errors.New("unexpected nested record")
		}
		fields = append(fields, string(c.Bytes()))
	}
	return fields, nil
}
func atomicFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
func lock(dir, name string, wait bool) (func(), error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	op := syscall.LOCK_EX
	if !wait {
		op |= syscall.LOCK_NB
	}
	if err = syscall.Flock(int(f.Fd()), op); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s is busy: %w", name, err)
	}
	return func() { f.Close() }, nil
}
func registry() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "muh-disk"), nil
}
func Repos() ([]string, error) {
	dir, err := registry()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "repos"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decode(raw)
}
func remember(path string) error {
	dir, err := registry()
	if err != nil {
		return err
	}
	done, err := lock(dir, "registry.lock", true)
	if err != nil {
		return err
	}
	defer done()
	repos, err := Repos()
	if err != nil {
		return err
	}
	for _, r := range repos {
		if r == path {
			return nil
		}
	}
	return atomicFile(filepath.Join(dir, "repos"), encode(append(repos, path)...))
}
func safePath(p string) bool {
	if p == "" || p == "." || !filepath.IsLocal(p) || filepath.Clean(p) != p {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		switch strings.ToLower(part) {
		case ".git", ".muh-disk":
			return false
		}
		if strings.HasPrefix(part, ".muh-disk-part-") {
			return false
		}
	}
	return true
}

// Plain worktree files only. A symlinked ancestor could lead into Git's own state.
func checkParents(root, relative string) error {
	if !filepath.IsLocal(relative) || filepath.Clean(relative) != relative {
		return fmt.Errorf("invalid relative path %q", relative)
	}
	current := root
	for _, p := range strings.Split(filepath.Dir(relative), "/") {
		current = filepath.Join(current, p)
		st, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("move the non-directory at %s before continuing", current)
		}
	}
	return nil
}
func regular(root, path string) (*os.File, error) {
	if err := checkParents(root, path); err != nil {
		return nil, err
	}
	full := filepath.Join(root, path)
	st, err := os.Lstat(full)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	actual, err := f.Stat()
	if err == nil && !os.SameFile(st, actual) {
		err = fmt.Errorf("%s changed during open", path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func readLimited(r io.Reader, n int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, n+1))
	if int64(len(b)) > n {
		return nil, errors.New("record too large")
	}
	return b, err
}
