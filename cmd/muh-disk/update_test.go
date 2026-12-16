//go:build linux && !android && amd64

package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRelease func(*http.Request) (*http.Response, error)

func (f fakeRelease) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDownloadUpdate(t *testing.T) {
	const payload = "linux build"
	const name = "muh-disk-v1.2.3-linux-amd64.tar.gz"
	for _, tc := range []string{"success", "existing", "collision", "bad checksum", "missing sum", "duplicate sum", "interrupt", "bad tag", "no release"} {
		t.Run(tc, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			saveExisting := func() {
				if err := os.WriteFile(name, []byte("owner"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "existing" {
				saveExisting()
			}
			transport := fakeRelease(func(req *http.Request) (*http.Response, error) {
				resp := &http.Response{StatusCode: 200, Header: make(http.Header), Body: http.NoBody, Request: req}
				switch req.URL.String() {
				case releases + "latest":
					resp.StatusCode = 302
					resp.Header.Set("Location", releases+"tag/v1.2.3")
					if tc == "bad tag" {
						resp.Header.Set("Location", "https://example.org/tag/v1.2.3")
					}
					if tc == "no release" {
						resp.StatusCode = 404
					}
				case releases + "download/v1.2.3/SHA256SUMS":
					sum := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(payload)), linuxArchive)
					if tc == "duplicate sum" {
						sum += sum
					}
					if tc == "missing sum" {
						sum = ""
					}
					resp.Body = io.NopCloser(strings.NewReader(sum))
				case releases + "download/v1.2.3/" + linuxArchive:
					body := payload
					switch tc {
					case "existing":
						t.Fatal("requested an existing file")
					case "collision":
						saveExisting()
					case "bad checksum":
						body = "tampered"
					case "interrupt":
						resp.Body = io.NopCloser(io.MultiReader(strings.NewReader("half"), brokenRead{}))
						return resp, nil
					}
					resp.Body = io.NopCloser(strings.NewReader(body))
				default:
					t.Fatal(req.URL)
				}
				return resp, nil
			})
			dest, err := downloadUpdate(t.Context(), transport)
			if (tc == "success") != (err == nil) {
				t.Fatalf("%q %v", dest, err)
			}
			want := ""
			switch tc {
			case "success":
				if dest != filepath.Join(dir, name) {
					t.Fatal(dest)
				}
				want = payload
			case "existing", "collision":
				want = "owner"
			}
			files, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if want == "" {
				if len(files) != 0 {
					t.Fatal(files)
				}
				return
			}
			got, err := os.ReadFile(name)
			if err != nil || len(files) != 1 || string(got) != want {
				t.Fatal(files, string(got), err)
			}
		})
	}
}

type brokenRead struct{}

func (brokenRead) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
