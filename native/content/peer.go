package content

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UberDever/muh-disk/native/internal/atomicfile"
	"golang.org/x/sys/unix"
)

type Peer struct {
	Address string
	ID      string
	Name    string `json:",omitempty"`
}

const deviceNameHeader = "Muh-Disk-Device-Name"

// A peer label is shown verbatim in terminals, logs and Android text.
func displayName(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 256 || !utf8.ValidString(s) || strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return ""
	}
	return s
}

func (p Peer) Label() string {
	if name := displayName(p.Name); name != "" {
		return name
	}
	if p.ID == "" {
		return "Unknown peer"
	}
	return "Unknown peer · " + p.ID[:min(8, len(p.ID))]
}

// ListEntry keeps the invitation available as a single copyable field.
func (p Peer) ListEntry() string {
	invite := p.Address + "#" + p.ID
	if name := displayName(p.Name); name != "" {
		return name + "\t" + invite
	}
	return invite
}

// Limit silence during each block request. A transfer can run as long as it
// receives bytes, and can continue on another peer after a connection stalls.
const defaultBlockIdleTimeout = 10 * time.Second

type Node struct {
	diskBlocks
	staging          string
	stageCache       *archiveCache
	id               string
	cert             tls.Certificate
	mu               sync.Mutex
	clients          map[Peer]*http.Client
	blockIdleTimeout time.Duration
	deviceName       func() string
	observeName      func(string, string)
}

func (n *Node) ID() string { return n.id }

// SetPeerNames attaches repository labels before the node starts serving or dialing.
func (n *Node) SetPeerNames(local func() string, observed func(id, name string)) {
	n.deviceName, n.observeName = local, observed
}

func (n *Node) advertiseName(h http.Header) {
	if n.deviceName != nil {
		if name := displayName(n.deviceName()); name != "" {
			h.Set(deviceNameHeader, name)
		}
	}
}

func (n *Node) learnName(id string, h http.Header) {
	if name := displayName(h.Get(deviceNameHeader)); name != "" && n.observeName != nil {
		n.observeName(id, name)
	}
}

// Open creates one stable identity per state directory. Concurrent CLI and
// daemon opens cannot publish different keys.
func Open(stateDir string) (*Node, error) {
	if stateDir == "" {
		return nil, errors.New("empty content state directory")
	}
	blocks := filepath.Join(stateDir, "blocks")
	if err := os.MkdirAll(blocks, 0700); err != nil {
		return nil, err
	}
	stateDir, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		return nil, err
	}
	staging := filepath.Join(stateDir, "staging")
	if err := os.MkdirAll(staging, 0700); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(staging); err != nil || !fi.IsDir() {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("staging path must be a directory")
	}
	if err := clearAbandonedStages(staging); err != nil {
		return nil, err
	}
	seed, err := loadSeed(stateDir)
	if err != nil {
		return nil, err
	}
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid repo peer identity")
	}
	key := ed25519.NewKeyFromSeed(seed)
	pub := key.Public().(ed25519.PublicKey)
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-24 * time.Hour), NotAfter: now.AddDate(5, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		return nil, err
	}
	return &Node{diskBlocks: diskBlocks(blocks), staging: staging, stageCache: newArchiveCache(), id: fingerprint(pub), cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, clients: make(map[Peer]*http.Client), blockIdleTimeout: defaultBlockIdleTimeout}, nil
}

func loadSeed(dir string) ([]byte, error) {
	path := filepath.Join(dir, "identity.key")
	seed, err := os.ReadFile(path)
	if !errors.Is(err, os.ErrNotExist) {
		return seed, err
	}
	seed = make([]byte, ed25519.SeedSize)
	if _, err = rand.Read(seed); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, ".identity-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(seed); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	err = unix.Renameat2(unix.AT_FDCWD, f.Name(), unix.AT_FDCWD, path, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) {
		err = os.Link(f.Name(), path)
	}
	if errors.Is(err, os.ErrExist) {
		return os.ReadFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("create repo identity: %w", err)
	}
	return seed, atomicfile.SyncDir(dir)
}

func fingerprint(key ed25519.PublicKey) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}

func certID(cert *x509.Certificate) (string, error) {
	pk, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return "", errors.New("peer certificate needs an Ed25519 public key")
	}
	return fingerprint(pk), nil
}

func validateAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || strings.ContainsAny(host, "/?#@\\ \t\r\n%") {
		return errors.New("peer address must be host:port (use [IPv6]:port for IPv6)")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return errors.New("peer port must be 1..65535")
	}
	return nil
}

func validHex(s string, length int) bool {
	if len(s) != length || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func ValidatePeer(p Peer) error {
	if !validHex(p.ID, 64) {
		return errors.New("peer ID must be the full 64-character fingerprint shown by the device")
	}
	return validateAddr(p.Address)
}

// ParseInvitation reads the address and fingerprint printed by whoami and peer list.
func ParseInvitation(invitation string) (Peer, error) {
	invitation = strings.TrimSpace(invitation)
	var name string
	if label, address, ok := strings.Cut(invitation, "\t"); ok {
		name, invitation = displayName(label), address
	}
	addr, id, found := strings.Cut(invitation, "#")
	if !found {
		return Peer{}, errors.New("paste the address#ID from the other device’s whoami")
	}
	p := Peer{Address: addr, ID: id, Name: name}
	return p, ValidatePeer(p)
}

func peerConfig(verify func(string) error) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		// Paired device keys are our trust anchors. Web-PKI host names are
		// inappropriate on this private LAN transport.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) != 1 {
				return errors.New("expected one peer certificate")
			}
			id, err := certID(cs.PeerCertificates[0])
			if err != nil {
				return err
			}
			return verify(id)
		},
	}
}

// Probe retrieves the fingerprint the other device shows in its pairing UI.
// The caller compares this with the other device before trusting it.
func Probe(ctx context.Context, address string) (string, error) {
	peer, err := ProbePeer(ctx, address)
	return peer.ID, err
}

// ProbePeer reads the displayed name and TLS fingerprint in the same handshake.
func ProbePeer(ctx context.Context, address string) (Peer, error) {
	if err := validateAddr(address); err != nil {
		return Peer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var id string
	tr := &http.Transport{TLSClientConfig: peerConfig(func(got string) error { id = got; return nil }), DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+address+"/muh-disk/v1/head", nil)
	if err != nil {
		return Peer{}, err
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return Peer{}, networkCause(err)
	}
	defer resp.Body.Close()
	if err := checkFormatHeader(resp.Header); err != nil {
		return Peer{}, err
	}
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusOK {
		return Peer{}, fmt.Errorf("pairing probe: %s", resp.Status)
	}
	return Peer{Address: address, ID: id, Name: displayName(resp.Header.Get(deviceNameHeader))}, nil
}

type peerDialer func(context.Context, string, string) (net.Conn, error)

type networkClients struct {
	node    *Node
	dial    peerDialer
	clients map[Peer]*http.Client
}

type networkClientsKey struct{}

// WithDialer isolates a cycle's connections from the normal transport pool.
// TLS authentication is identical, and every new connection uses dial.
func (n *Node) WithDialer(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error)) context.Context {
	scope := &networkClients{node: n, dial: dial, clients: make(map[Peer]*http.Client)}
	context.AfterFunc(ctx, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		for _, client := range scope.clients {
			client.CloseIdleConnections()
		}
		clear(scope.clients)
	})
	return context.WithValue(ctx, networkClientsKey{}, scope)
}

func (n *Node) client(ctx context.Context, p Peer) (*http.Client, error) {
	if err := ValidatePeer(p); err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	clients := n.clients
	dial := (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	if scoped, ok := ctx.Value(networkClientsKey{}).(*networkClients); ok {
		if scoped.node != n || scoped.dial == nil {
			return nil, errors.New("invalid network binding for repository")
		}
		clients, dial = scoped.clients, scoped.dial
	}
	p.Name = "" // Transport identity is the endpoint and pinned key.
	if client := clients[p]; client != nil {
		return client, nil
	}
	cfg := peerConfig(func(id string) error {
		if id != p.ID {
			return errors.New("peer fingerprint changed; check the identity on the remote device")
		}
		return nil
	})
	cfg.Certificates = []tls.Certificate{n.cert}
	t := &http.Transport{
		DialContext:     dial,
		TLSClientConfig: cfg, TLSHandshakeTimeout: 8 * time.Second,
		IdleConnTimeout: 30 * time.Second, MaxIdleConnsPerHost: 2, ResponseHeaderTimeout: 2 * time.Minute,
		DisableCompression: true,
	}
	client := &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	clients[p] = client
	return client, nil
}

func (n *Node) Close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, client := range n.clients {
		client.CloseIdleConnections()
	}
	clear(n.clients)
}
