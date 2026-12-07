package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func registryDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "muh-disk", "native", "repos"), nil
}

// One pointer file per worktree keeps unrelated enrollments independent and
// allows two repo create/delete operations to complete concurrently.
func register(root string, enroll bool) error {
	dir, err := registryDir()
	if err != nil {
		return err
	}
	path, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(path))))
	if !enroll {
		err := os.Remove(dst)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pointer-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(path)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), dst)
}

func listRepos() (string, error) {
	dir, err := registryDir()
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var paths []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() || len(entry.Name()) != sha256.Size*2 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		paths = append(paths, string(data))
	}
	sort.Strings(paths)
	return strings.Join(paths, "\n"), nil
}
