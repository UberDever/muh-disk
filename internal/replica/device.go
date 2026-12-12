package replica

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// One private catalog owns the TLS key, address book and all local grants.
// A grant also names the private registration. Copying a repository cannot
// silently acquire another local folder's permissions.
type deviceState struct {
	Fingerprint string
	Name        string
	Port        int
	Peers       []Peer
	Access      map[string][]string
}

type Device struct {
	acceptMu sync.Mutex
	host     *Repo
	mu       sync.Mutex
	state    atomic.Pointer[deviceState]
	routes   map[string]*Repo
}

type Offer struct {
	ID, Name, Rules string
}

const offersPath = "/v4/shares"
const repoHeader = "Muh-Repository"

func OpenDevice(dir string, journal *Journal, scheduled bool) (*Device, error) {
	if scheduled {
		return newDevice(dir, journal, scheduledPeerNetwork(), "Android")
	}
	return newDevice(dir, journal, systemPeerNetwork(), "Android")
}

func newDevice(dir string, journal *Journal, network *peerNetwork, name string) (*Device, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	state := deviceState{Name: name, Access: map[string][]string{}}
	err := readJSON(filepath.Join(dir, "device.json"), &state)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	exists := err == nil
	if exists && (state.Fingerprint == "" || state.Access == nil) {
		return nil, errors.New("invalid device registration")
	}
	h := &Repo{Root: dir, log: journal, network: network, ID: state.Fingerprint}
	if err := h.loadIdentity(exists); err != nil {
		return nil, fmt.Errorf("open device identity: %w", err)
	}
	d := &Device{host: h, routes: make(map[string]*Repo)}
	h.hub = d
	state.Fingerprint = h.ID
	if !exists {
		if err := writeJSON(filepath.Join(dir, "device.json"), state); err != nil {
			return nil, err
		}
	}
	d.state.Store(&state)
	h.ctx, h.stop = context.WithCancel(context.Background())
	ready := make(chan struct{})
	h.checkoutWG.Add(1)
	go h.listenPeers(ready)
	<-ready
	return d, nil
}

func (d *Device) Close()                       { d.host.stop(); d.host.checkoutWG.Wait() }
func (d *Device) Invitation() (string, string) { return d.host.Invitation() }
func (d *Device) Name() string                 { return d.state.Load().Name }
func (d *Device) Peers() []Peer                { return slices.Clone(d.state.Load().Peers) }
func (d *Device) peer(id string) (Peer, bool) {
	for _, p := range d.state.Load().Peers {
		if p.ID == id {
			return p, true
		}
	}
	return Peer{}, false
}
func (s *deviceState) apply(root string, c *Config) {
	c.Device, c.Port = s.Name, s.Port
	ids := s.Access[grantKey(root, c.RepositoryID)]
	c.Peers = nil
	for _, p := range s.Peers {
		if slices.Contains(ids, p.ID) {
			c.Peers = append(c.Peers, p)
		}
	}
	c.Session = slices.DeleteFunc(slices.Clone(c.Session), func(id string) bool { return !slices.Contains(ids, id) })
}
func grantKey(root, id string) string { return filepath.Base(root) + "/" + id }

func (d *Device) update(change func(*deviceState) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	state := *d.state.Load()
	state.Peers = slices.Clone(state.Peers)
	state.Access = maps.Clone(state.Access)
	if err := change(&state); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(d.host.Root, "device.json"), state); err != nil {
		return err
	}
	d.state.Store(&state)
	return nil
}
func (d *Device) Rename(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("enter a device name")
	}
	return d.update(func(s *deviceState) error { s.Name = name; return nil })
}
func (d *Device) Pair(name, invite string) error {
	addr, id, ok := strings.Cut(strings.TrimSpace(invite), "#")
	host, port, err := net.SplitHostPort(addr)
	n, e := strconv.ParseUint(port, 10, 16)
	if !ok || err != nil || host == "" || e != nil || n == 0 || !validDeviceHex(id, 64) || id == d.host.ID {
		return errors.New("use the other device’s 0.4 invitation")
	}
	p := Peer{Address: addr, ID: id, Name: strings.TrimSpace(name)}
	return d.update(func(s *deviceState) error {
		for i, old := range s.Peers {
			if old.ID == p.ID {
				s.Peers[i] = p
				return nil
			}
		}
		s.Peers = append(s.Peers, p)
		return nil
	})
}
func validDeviceHex(s string, size int) bool {
	if len(s) != size || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func (d *Device) Unpair(id string) error {
	return d.update(func(s *deviceState) error {
		before := len(s.Peers)
		s.Peers = slices.DeleteFunc(s.Peers, func(p Peer) bool { return p.ID == id })
		if len(s.Peers) == before {
			return errors.New("unknown device")
		}
		for k, ids := range s.Access {
			if i := slices.Index(ids, id); i >= 0 {
				s.Access[k] = slices.Delete(slices.Clone(ids), i, i+1)
			}
		}
		return nil
	})
}

// Share changes the local authorization for one repository only.
func (r *Repo) Share(id string, allow bool) error {
	d := r.device
	if d == nil {
		return errors.New("open the device catalog first")
	}
	key := grantKey(r.Root, r.Config().RepositoryID)
	var peer Peer
	err := d.update(func(s *deviceState) error {
		var ok bool
		peer, ok = d.peer(id)
		if !ok {
			return errors.New("pair this device first")
		}
		if r.ctx.Err() != nil {
			return errors.New("repository closed")
		}
		ids := slices.Clone(s.Access[key])
		i := slices.Index(ids, id)
		if i < 0 && allow {
			ids = append(ids, id)
		}
		if i >= 0 && !allow {
			ids = slices.Delete(ids, i, i+1)
		}
		s.Access[key] = ids
		return nil
	})
	if err == nil {
		msg := "Stopped sharing with "
		if allow {
			msg = "Shared repository with "
		}
		r.event("result", msg+peer.Label())
	}
	return err
}
func (d *Device) Offers(ctx context.Context, id string) ([]Offer, error) {
	p, ok := d.peer(id)
	if !ok {
		return nil, errors.New("unknown device")
	}
	b, _, err := d.host.request(ctx, p, "GET", offersPath, "", nil, 2<<20)
	if err != nil {
		return nil, err
	}
	var offers []Offer
	if err = json.Unmarshal(b, &offers); err != nil {
		return nil, err
	}
	for _, o := range offers {
		if !validDeviceHex(o.ID, 24) || len(o.Name) > 255 || !safePath(o.Name) || filepath.Base(o.Name) != o.Name {
			return nil, errors.New("invalid repository offer")
		}
		if _, err := newMIMEPolicy(o.Rules); err != nil {
			return nil, err
		}
	}
	return offers, nil
}

func (d *Device) register(r *Repo) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := r.Config().RepositoryID
	if d.routes[id] != nil {
		return errors.New("repository already open on this device")
	}
	r.handler = r.repoHandler()
	d.routes[id] = r
	return nil
}
func (d *Device) unregister(r *Repo) {
	d.mu.Lock()
	id := r.Config().RepositoryID
	if d.routes[id] == r {
		delete(d.routes, id)
	}
	d.mu.Unlock()
	r.requests.Wait()
}
func (d *Device) notify() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.routes {
		r.peerWake.notify()
	}
}
func (d *Device) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	id := clientID(q)
	if _, ok := d.peer(id); !ok {
		http.Error(w, "unpaired device", http.StatusForbidden)
		return
	}
	if q.Method == "GET" && q.URL.Path == offersPath {
		offers := []Offer{}
		d.mu.Lock()
		for key, r := range d.routes {
			c := r.Config()
			if r.ctx.Err() == nil && allowed(c, id) {
				offers = append(offers, Offer{key, c.Name, r.BlobRules()})
			}
		}
		d.mu.Unlock()
		slices.SortFunc(offers, func(a, b Offer) int { return strings.Compare(a.Name, b.Name) })
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(offers)
		return
	}
	key := q.Header.Get(repoHeader)
	d.mu.Lock()
	r := d.routes[key]
	if r == nil || r.ctx.Err() != nil || !allowed(r.Config(), id) {
		d.mu.Unlock()
		http.Error(w, "repository unavailable or not shared", http.StatusForbidden)
		return
	}
	r.requests.Add(1)
	d.mu.Unlock()
	defer r.requests.Done()
	ctx, cancel := context.WithCancel(q.Context())
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	defer cancel()
	w.Header().Set(repoHeader, key)
	r.handler.ServeHTTP(w, q.WithContext(ctx))
}
func allowed(c Config, id string) bool {
	return slices.ContainsFunc(c.Peers, func(p Peer) bool { return p.ID == id })
}

// OpenFolder accepts a new folder (rules supplied) or opens an existing
// registration. A scheduled window never initializes a new folder.
func (d *Device) OpenFolder(root, folder string, scheduled bool, rules *string) (*Repo, error) {
	return d.open(root, folder, scheduled, rules, "")
}

func (d *Device) open(root, folder string, scheduled bool, rules *string, id string) (*Repo, error) {
	if filepath.Dir(root) != d.host.Root {
		return nil, errors.New("registration outside device catalog")
	}
	var create []mimePolicy
	if rules != nil {
		m, err := newMIMEPolicy(*rules)
		if err != nil {
			return nil, err
		}
		create = []mimePolicy{m}
	}
	return openOnDevice(d, id, root, filepath.Base(folder), folder, d.host.log, d.host.network, scheduled, create...)
}

// Accept copies the offered identity and immutable policy. The owner chooses
// the local folder. Accepting never replaces another Git registry.
func (d *Device) Accept(root, folder, from string, o Offer) (*Repo, error) {
	if _, ok := d.peer(from); !ok || !validDeviceHex(o.ID, 24) {
		return nil, errors.New("invalid device or offer")
	}
	// The CLI can accept a share while all other repositories are closed.
	d.acceptMu.Lock()
	defer d.acceptMu.Unlock()
	attached, inactive, err := ReadRegistrations(d.host.Root)
	if err != nil {
		return nil, err
	}
	for _, cfg := range attached {
		if cfg.RepositoryID == o.ID {
			return nil, errors.New("repository already registered; share it with this device from Peers")
		}
	}
	for _, cfg := range inactive {
		if cfg.RepositoryID == o.ID {
			return nil, errors.New("repository already registered; attach or forget the detached copy first")
		}
	}
	r, err := d.open(root, folder, false, &o.Rules, o.ID)
	if err != nil {
		return nil, err
	}
	if err = r.Share(from, true); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func repositoryID(store, want string) (string, error) {
	dir, err := os.OpenRoot(store)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	const name = "repository-id"
	f, err := openRegular(dir, name)
	if os.IsNotExist(err) {
		if want != "" {
			return "", errors.New("registered folder is missing its repository ID")
		}
		want = RandomID()
		if err = atomicWrite(filepath.Join(store, name), []byte(want)); err != nil {
			return "", err
		}
		return want, nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := readLimit(f, 24)
	if err != nil {
		return "", err
	}
	if !validDeviceHex(string(b), 24) || want != "" && want != string(b) {
		return "", errors.New("invalid or changed repository ID")
	}
	return string(b), nil
}
