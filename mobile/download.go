package mobile

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"time"
)

// HelperDownload serves only the APK's bundled executable on device loopback.
type HelperDownload struct {
	url, digest string
	server      *http.Server
	timer       *time.Timer
}

func NewHelperDownload(binary []byte) (*HelperDownload, error) {
	data := bytes.Clone(binary)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	path := "/" + rand.Text()
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, WriteTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(data)
	})}
	h := &HelperDownload{url: "http://" + l.Addr().String() + path, digest: fmt.Sprintf("%x", sha256.Sum256(data)), server: srv}
	h.timer = time.AfterFunc(5*time.Minute, func() { srv.Close() })
	go srv.Serve(l)
	return h, nil
}
func (h *HelperDownload) URL() string    { return h.url }
func (h *HelperDownload) Digest() string { return h.digest }
func (h *HelperDownload) Close()         { h.timer.Stop(); h.server.Close() }
