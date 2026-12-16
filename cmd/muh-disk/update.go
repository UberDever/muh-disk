//go:build linux && !android

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const releases = "https://github.com/UberDever/muh-disk/releases/"
const linuxArchive = "muh-disk-linux-amd64.tar.gz"

var releaseTag = regexp.MustCompile("^v[0-9]+[.][0-9]+[.][0-9]+$")

// Pin the tag before getting the checksum and archive so a new release
// between requests can't mix two versions. No account or API token needed.
func downloadUpdate(ctx context.Context, transport http.RoundTripper) (string, error) {
	if runtime.GOARCH != "amd64" {
		return "", fmt.Errorf("no Linux release for %s", runtime.GOARCH)
	}
	client := http.Client{Transport: transport, Timeout: 3 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if via[0].URL.String() == releases+"latest" {
			return http.ErrUseLastResponse
		}
		if len(via) > 5 || req.URL.Scheme != "https" {
			return errors.New("invalid GitHub release redirect")
		}
		return nil
	}}
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, releases+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "muh-disk-updater")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if path == "latest" && resp.StatusCode >= 300 && resp.StatusCode < 400 || path != "latest" && resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		resp.Body.Close()
		return nil, fmt.Errorf("GitHub returned %s for %s", resp.Status, path)
	}
	latest, err := get("latest")
	if err != nil {
		return "", err
	}
	latest.Body.Close()
	loc, err := latest.Location()
	if err != nil {
		return "", err
	}
	tag, ok := strings.CutPrefix(loc.String(), releases+"tag/")
	if !ok || !releaseTag.MatchString(tag) {
		return "", errors.New("unexpected GitHub release tag")
	}
	base := "download/" + tag + "/"
	sums, err := get(base + "SHA256SUMS")
	if err != nil {
		return "", err
	}
	expected, err := linuxChecksum(sums.Body)
	sums.Body.Close()
	if err != nil {
		return "", err
	}

	dest, err := filepath.Abs("muh-disk-" + tag + "-linux-amd64.tar.gz")
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(dest); err == nil {
		return "", fmt.Errorf("%s already exists", dest)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	archive, err := get(base + linuxArchive)
	if err != nil {
		return "", err
	}
	defer archive.Body.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".muh-disk-update-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	const maxSize = 128 << 20
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(archive.Body, maxSize+1))
	closeErr := tmp.Close()
	if err != nil || closeErr != nil {
		return "", errors.Join(err, closeErr)
	}
	if n == 0 || n > maxSize {
		return "", errors.New("invalid Linux archive size")
	}
	if hex.EncodeToString(h.Sum(nil)) != expected {
		return "", errors.New("Linux archive SHA-256 mismatch")
	}
	// A second updater or a user may have created dest during the download.
	err = unix.Renameat2(unix.AT_FDCWD, tmp.Name(), unix.AT_FDCWD, dest, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) {
		err = os.Link(tmp.Name(), dest)
	}
	if err != nil {
		return "", fmt.Errorf("save %s: %w", dest, err)
	}
	return dest, nil
}

func linuxChecksum(r io.Reader) (string, error) {
	const limit = 16 << 10
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return "", err
	}
	if len(data) > limit {
		return "", errors.New("release checksum file too large")
	}
	var sum string
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != linuxArchive {
			continue
		}
		if sum != "" {
			return "", errors.New("duplicate Linux archive checksum")
		}
		b, err := hex.DecodeString(fields[0])
		if err != nil || len(b) != sha256.Size {
			return "", errors.New("invalid Linux archive checksum")
		}
		sum = strings.ToLower(fields[0])
	}
	if sum == "" {
		return "", errors.New("missing Linux archive checksum")
	}
	return sum, nil
}
