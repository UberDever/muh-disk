// Package pairui carries OpenSSH prompts between the Android app and its
// Termux helper. The private command intent passes a one-session capability.
package pairui

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Request struct {
	Kind    string   `json:"kind"`
	Text    string   `json:"text"`
	Choices []string `json:"choices,omitempty"`
}

type capability struct {
	Port  int
	Cert  []byte
	Token string
}
type question struct {
	request Request
	answer  chan string
	ctx     context.Context
}

type Session struct {
	config    capability
	server    *http.Server
	questions chan *question
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	current   *question
}

func Listen() (*Session, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	listener, err := tls.Listen("tcp4", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	s := &Session{ctx: ctx, cancel: cancel, config: capability{listener.Addr().(*net.TCPAddr).Port, der, rand.Text()}, questions: make(chan *question)}
	s.server = &http.Server{Handler: http.HandlerFunc(s.handle), ReadTimeout: 10 * time.Second, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 4096}
	go s.server.Serve(listener)
	go func() { <-ctx.Done(); s.server.Close() }()
	return s, nil
}

func (s *Session) Ticket() string {
	raw, _ := json.Marshal(s.config)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func (s *Session) Close() { s.cancel() }

func (s *Session) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.URL.Path != "/prompt" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.config.Token)) != 1 {
		http.Error(w, "invalid session", 403)
		return
	}
	var p Request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&p); err != nil {
		http.Error(w, "invalid prompt", 400)
		return
	}
	if p.Kind == "active" {
		json.NewEncoder(w).Encode("active")
		return
	}
	q := &question{p, make(chan string, 1), r.Context()}
	select {
	case s.questions <- q:
	case <-r.Context().Done():
		return
	case <-s.ctx.Done():
		return
	}
	select {
	case answer := <-q.answer:
		json.NewEncoder(w).Encode(answer)
	case <-s.ctx.Done():
		http.Error(w, "pairing cancelled", 410)
	case <-r.Context().Done():
	}
}

func (s *Session) Next() (string, error) {
	select {
	case q := <-s.questions:
		s.mu.Lock()
		s.current = q
		s.mu.Unlock()
		raw, err := json.Marshal(q.request)
		return string(raw), err
	case <-s.ctx.Done():
		return "", s.ctx.Err()
	}
}

func (s *Session) Answer(value string) error {
	s.mu.Lock()
	q := s.current
	s.current = nil
	s.mu.Unlock()
	if q == nil {
		return errors.New("prompt expired")
	}
	select {
	case q.answer <- value:
		return nil
	case <-q.ctx.Done():
		return q.ctx.Err()
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

func Ask(ticket string, p Request) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(ticket)
	if err != nil {
		return "", err
	}
	var c capability
	if err = json.Unmarshal(raw, &c); err != nil {
		return "", err
	}
	cert, err := x509.ParseCertificate(c.Cert)
	if err != nil {
		return "", err
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 15 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	body, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest("POST", "https://127.0.0.1:"+strconv.Itoa(c.Port)+"/prompt", strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("pairing dialog closed (%d)", res.StatusCode)
	}
	var answer string
	err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&answer)
	return answer, err
}
