package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

func registryDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "muh-disk", "native", "repos"), nil
}

func registrationPath(dir, canonicalRoot string) string {
	return filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(canonicalRoot))))
}

// One pointer file per worktree keeps the local registry independent of
// each repo’s identity, rules, port and transfer state.
func register(root string, enroll bool) error {
	dir, err := registryDir()
	if err != nil {
		return err
	}
	path, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	dst := registrationPath(dir, path)
	if !enroll {
		return removeRegistration(dir, path)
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
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return err
	}
	return syncRegistry(dir)
}
func removeRegistration(dir, path string) error {
	if err := os.Remove(registrationPath(dir, path)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return syncRegistry(dir)
}

// The registry already stores the canonical path. Resolving it again would
// fail for a removed directory or could follow its replacement into another repo.
func forgetRegistration(ctx context.Context, path string) (string, error) {
	lock, err := lockEnrollments(ctx)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	dir, err := registryDir()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(registrationPath(dir, path))
	if errors.Is(err, os.ErrNotExist) {
		return "Already absent from repo list: " + path, nil
	}
	if err != nil {
		return "", err
	}
	if string(data) != path {
		return "", fmt.Errorf("registration path mismatch for %s", path)
	}
	reply, owner, err := connectOrLock(ctx, registeredAddress(path), []string{"daemon", "stop"})
	if err != nil {
		return "", err
	}
	if owner != nil {
		defer owner.Close()
	}
	if reply.Error != "" {
		return "", errors.New(reply.Error)
	}
	if err := removeRegistration(dir, path); err != nil {
		return "", err
	}
	return "Forgot " + path, nil
}

func syncRegistry(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func registeredRoots() ([]string, error) {
	dir, err := registryDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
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
			return nil, err
		}
		paths = append(paths, string(data))
	}
	sort.Strings(paths)
	return paths, nil
}

func listRepos() (string, error) {
	paths, err := registeredRoots()
	return strings.Join(paths, "\n"), err
}

// Keep the path-list read, port reservation and enrollment-pointer publication
// together across processes without another registry file or a stale lock.
func lockEnrollments(ctx context.Context) (*net.UnixConn, error) {
	addr := &net.UnixAddr{Name: fmt.Sprintf("@muh-disk-enroll-%d", os.Geteuid()), Net: "unixgram"}
	for {
		lock, err := net.ListenUnixgram("unixgram", addr)
		if !errors.Is(err, syscall.EADDRINUSE) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}
