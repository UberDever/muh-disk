package replica

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UberDever/muh-disk/internal/gitdb"
)

type Peer struct{ Address, ID, Name string }

func (p Peer) Label() string {
	if p.Name == "" || p.Name == p.Address {
		return p.Address
	}
	return p.Name + " · " + p.Address
}

type Config struct {
	RepositoryID               string       `json:",omitempty"`
	MIMESignature              string       `json:",omitempty"`
	CheckoutCheckpointMigrated bool         `json:",omitempty"`
	SyncSchedule               SyncSchedule `json:",omitzero"`
	LastSyncSlot               int64        `json:",omitempty"`
	LocalRemovalsMigrated      bool         `json:",omitempty"`
	Folder                     string       `json:",omitempty"`
	ArchiveFolder              string       `json:",omitempty"`
	ArchiveDays                int          `json:",omitempty"`
	ArchiveLastRun             int64        `json:",omitempty"`
	ArchiveNextRun             int64        `json:",omitempty"`
	Session                    []string
	Name, Device               string
	Port                       int
	Peers                      []Peer
}
type Draft struct {
	Submitted      bool `json:",omitempty"`
	Base           string
	Data           []byte
	Staged, Remove bool
	// Erase holds the expected working-file digest until a confirmed Remove finishes.
	Erase string `json:",omitempty"`
}
type Event struct {
	At                   time.Time
	Repo, Level, Message string
	Summary              string `json:",omitempty"`
}
type Journal struct {
	lifecycle sync.Mutex
	disk      *diskLogs
	mu        sync.Mutex
	histories map[string]*eventHistory
	Notify    func()
	// Output receives new events only. Set it before starting producers.
	Output func(Event)
}

type eventHistory struct {
	events, recent []Event
	unsaved        int
}

// Use the registration root even if two repositories have the same display
// name. An empty root identifies events that belong to the app itself.
func (j *Journal) historyLocked(repo string) *eventHistory {
	if j.histories == nil {
		j.histories = make(map[string]*eventHistory)
	}
	if j.histories[repo] == nil {
		j.histories[repo] = new(eventHistory)
	}
	return j.histories[repo]
}

func (j *Journal) Add(repo, level, msg string) {
	j.record(Event{At: time.Now(), Repo: repo, Level: level, Message: msg})
}
func (j *Journal) record(e Event) {
	j.mu.Lock()
	h := j.historyLocked(e.Repo)
	h.events = appendBounded(h.events, e, fullLimit)
	if e.isRecent() {
		h.recent = appendBounded(h.recent, e, recentLimit)
	}
	if j.disk != nil {
		j.disk.add(e)
	} else {
		h.unsaved = min(h.unsaved+1, len(h.events))
	}
	notify := j.Notify
	j.mu.Unlock()
	if j.Output != nil {
		j.Output(e)
	}
	if notify != nil {
		notify()
	}
}
func (j *Journal) SetNotify(fn func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.Notify = fn
}
func appendBounded(entries []Event, e Event, limit int) []Event {
	if len(entries) == limit {
		entries[0] = Event{}
		entries = entries[1:]
	}
	return append(entries, e)
}
func (j *Journal) Events(repo string, limit int) []Event {
	j.mu.Lock()
	defer j.mu.Unlock()
	return newest(j.historyLocked(repo).events, limit)
}
func (j *Journal) RecentEvents(repo string) []Event {
	j.mu.Lock()
	defer j.mu.Unlock()
	return newest(j.historyLocked(repo).recent, recentLimit)
}
func newest(events []Event, limit int) []Event {
	out := make([]Event, min(len(events), max(0, limit)))
	for i := range out {
		out[i] = events[len(events)-1-i]
	}
	return out
}

type Repo struct {
	device   *Device // shared device for a registered repository
	hub      *Device // non-nil on the device listener only
	handler  http.Handler
	requests sync.WaitGroup
	mimePolicy
	choices       map[string]choice // guarded by treeMu
	selectedCount atomic.Int64
	choiceView    atomic.Pointer[map[string]choice]
	draftView     atomic.Pointer[map[string]Draft]
	peerWake      peerWakeState
	mu            sync.Mutex
	archiveMu     sync.Mutex
	revision      atomic.Uint64
	configView    atomic.Pointer[Config]
	staged        atomic.Int64
	conflicts     atomic.Pointer[gitdb.ConflictPaths]
	registryHead  atomic.Pointer[string]
	checkpoint    atomic.Pointer[string]
	session       sync.Mutex
	// Peer requests and transfer workers hold a reader for their entire lifetime.
	// Manual GC takes the writer while collecting completed blobs.
	activity      sync.RWMutex
	running       int
	queue         []queuedTransfer
	Root, ID      string
	Folder, store string
	treeMu        sync.Mutex
	baselineMu    sync.Mutex
	baseline      map[string]string // immutable after publication
	checked       map[string]verifiedEntry
	checkout      chan struct{}
	replan        chan struct{}
	checkoutWG    sync.WaitGroup
	workers       sync.WaitGroup
	cfg           Config
	db            gitdb.DB
	blocks        string
	index         *blockIndex
	initIndex     func() error
	cert          tls.Certificate
	identityPEM   []byte
	ctx           context.Context
	stop          context.CancelFunc
	network       *peerNetwork
	service       atomic.Pointer[peerService]
	drafts        map[string]Draft
	jobs          map[string]*task
	target        string
	conflict      string
	log           *Journal
}

func Open(root, name string, log *Journal) (*Repo, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("enter a repository name")
	}
	return openRepo(root, name, "", log, systemPeerNetwork())
}

// OpenFolder attaches ordinary files in folder to a replica. Only the device
// identity, preferences and local checkout bookkeeping live in private storage.
func OpenFolder(root, folder string, log *Journal) (*Repo, error) {
	return openRepo(root, filepath.Base(folder), folder, log, systemPeerNetwork())
}

// CreateFolder initializes a new registry with immutable blob MIME rules.
func CreateFolder(root, folder, rules string, log *Journal) (*Repo, error) {
	policy, err := newMIMEPolicy(rules)
	if err != nil {
		return nil, err
	}
	return openReplica(root, filepath.Base(folder), folder, log, systemPeerNetwork(), false, policy)
}

// OpenForArchive opens an existing shared replica without a peer listener,
// transfer workers or checkout. A device job can run with no Activity or Wi-Fi.
func OpenForArchive(root string, log *Journal) (*Repo, error) {
	return openRepo(root, "", "", log, nil)
}

func openRepo(root, name, folder string, log *Journal, network *peerNetwork) (*Repo, error) {
	return openReplica(root, name, folder, log, network, false)
}

// OpenScheduled starts the saved listener. Discovery alone needs neither
// the blob locators nor a checkout of the working folder.
func OpenScheduled(root string, log *Journal) (*Repo, error) {
	return openReplica(root, "", "", log, scheduledPeerNetwork(), true)
}

func openReplica(root, name, folder string, log *Journal, network *peerNetwork, scheduled bool, create ...mimePolicy) (*Repo, error) {
	return openOnDevice(nil, "", root, name, folder, log, network, scheduled, create...)
}
func openOnDevice(device *Device, offerID, root, name, folder string, log *Journal, network *peerNetwork, scheduled bool, create ...mimePolicy) (*Repo, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	state, err := readRegistration(root)
	registered := err == nil
	if !registered && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read saved registration %s: %w", root, err)
	}
	cfg := state.Config
	if cfg.RepositoryID != "" && network != nil && device == nil {
		return nil, errors.New("open this repository through its device")
	}
	if offerID != "" && registered {
		return nil, errors.New("cannot replace an existing registration")
	}
	if !registered {
		cfg = Config{Name: name, Device: "Android"}
	}
	if network == nil && cfg.Folder == "" {
		return nil, errors.New("archive requires an existing shared repository")
	}
	if scheduled && cfg.Folder == "" {
		return nil, errors.New("scheduled sync requires a registered shared folder")
	}
	if folder != "" && cfg.Folder != "" && folder != cfg.Folder {
		return nil, errors.New("replica already has a folder")
	}
	if folder == "" {
		folder = cfg.Folder
	}
	migrating := folder != "" && cfg.Folder == ""
	store := root
	if folder != "" {
		if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder {
			return nil, errors.New("select an absolute folder path")
		}
		if cfg.Folder != "" {
			if _, err := os.Stat(filepath.Join(folder, ".muh-disk", "registry.git", "HEAD")); err != nil {
				return nil, fmt.Errorf("open shared repository %s: %w", folder, err)
			}
		} else if err := os.MkdirAll(folder, 0755); err != nil {
			return nil, err
		}
		actual, err := filepath.EvalSymlinks(folder)
		if err != nil || actual != folder {
			return nil, errors.New("select a real folder")
		}
		store = filepath.Join(folder, ".muh-disk")
		if err := prepareStore(root, store, offerID, create); err != nil {
			return nil, err
		}
		cfg.Folder = folder
	}
	if device != nil || cfg.RepositoryID != "" {
		if cfg.RepositoryID == "" {
			cfg.Session = nil
			cfg.LastSyncSlot = 0
			cfg.RepositoryID = offerID
		}
		cfg.RepositoryID, err = repositoryID(store, cfg.RepositoryID)
		if err != nil {
			return nil, err
		}
		if device != nil {
			device.state.Load().apply(root, &cfg)
		}
	}
	r := &Repo{device: device, network: network, checkout: make(chan struct{}, 1), Root: root, Folder: folder, store: store, cfg: cfg, blocks: filepath.Join(store, "blocks"), db: gitdb.DB(filepath.Join(store, "registry.git")), log: log, jobs: map[string]*task{}, drafts: map[string]Draft{}}
	if folder != "" {
		r.mimePolicy, err = loadMIMEPolicy(store)
		if err != nil {
			return nil, err
		}
		sig := r.signature()
		if registered && state.Folder != "" && cfg.MIMESignature != sig {
			return nil, errors.New("stored MIME rules differ from the original registration")
		}
		cfg.MIMESignature = sig
		r.cfg = cfg
	}
	r.identityPEM, r.ID = state.IdentityPEM, state.Fingerprint
	if device != nil {
		r.ID = device.host.ID
		r.identityPEM = nil
		r.cert = device.host.cert
	} else if network != nil {
		if err := r.loadIdentity(registered); err != nil {
			return nil, fmt.Errorf("load peer identity for %s: %w", cfg.Name, err)
		}
	}
	if folder == "" {
		for _, d := range []string{r.blocks, filepath.Join(store, "files")} {
			if e := os.MkdirAll(d, 0700); e != nil {
				return nil, e
			}
		}
		if e := r.db.Init(); e != nil {
			return nil, e
		}
	} else {
		r.initIndex = sync.OnceValue(func() error {
			index, err := openBlockIndex(root)
			r.index = index
			return err
		})
		if !scheduled || !cfg.LocalRemovalsMigrated {
			if err := r.prepareIndex(); err != nil {
				return nil, err
			}
		}
	}
	if e := readJSON(filepath.Join(root, "review.json"), &r.drafts); e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	initialDrafts := r.drafts
	r.draftView.Store(&initialDrafts)
	r.countStaged()
	if folder != "" && network != nil {
		if err := r.resumeFileRemovals(); err != nil {
			r.event("error", "Could not finish local removal: "+err.Error())
		}
	}
	if migrating {
		if err := r.restoreReviewFiles(); err != nil {
			return nil, err
		}
	}
	if folder != "" && network != nil && !r.cfg.LocalRemovalsMigrated {
		if err := r.migrateLocalRemovals(); err != nil {
			return nil, err
		}
		r.cfg.LocalRemovalsMigrated = true
	}
	var e error
	if network == nil || (scheduled && cfg.LocalRemovalsMigrated && (device != nil && state.RepositoryID != "" || device == nil && len(state.IdentityPEM) != 0)) {
		view := r.cfg
		r.configView.Store(&view)
	} else {
		if e = r.saveCfg(r.cfg); e != nil {
			return nil, e
		}
		event := "Loaded device ID "
		if !registered && device == nil {
			event = "Created peer ID "
		}
		r.event("info", event+r.ID+" · "+r.cfg.Folder)
	}
	head, err := r.db.Ref("HEAD")
	if err != nil {
		return nil, err
	}
	old, err := r.db.Ref(gitdb.Checkpoint)
	if err != nil {
		return nil, err
	}
	r.registryHead.Store(&head)
	r.checkpoint.Store(&old)
	r.ctx, r.stop = context.WithCancel(context.Background())
	if scheduled {
		r.primeScheduled()
	}
	if network == nil {
		return r, nil
	}
	r.replan = make(chan struct{}, 1)
	r.checkoutWG.Add(1)
	go r.planLoop()
	if device != nil {
		if err := device.register(r); err != nil {
			r.Close()
			return nil, err
		}
	} else {
		ready := make(chan struct{})
		r.checkoutWG.Add(1)
		go r.listenPeers(ready)
		<-ready
	}
	if folder != "" {
		r.checkoutWG.Add(1)
		go r.checkoutLoop()
	}
	r.event("done", "Repository open")
	if scheduled {
		return r, nil
	}
	if e = r.ResumeCheckout(); e != nil {
		r.Close()
		return nil, e
	}
	return r, nil
}

func (r *Repo) prepareIndex() error {
	if r.initIndex != nil {
		return r.initIndex()
	}
	return nil
}

func (r *Repo) ResumeCheckout() error {
	if err := r.prepareIndex(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Folder != "" {
		head, old := r.Heads()
		if head != "" && head == old {
			if st, err := os.Stat(filepath.Join(r.Root, "checkout.json")); os.IsNotExist(err) {
				r.baselineMu.Lock()
				r.baseline = nil
				r.baselineMu.Unlock()
				if err := r.invalidateCheckoutLocked(head); err != nil {
					return err
				}
			} else if err != nil {
				return err
			} else if !st.Mode().IsRegular() || st.Size() == 0 {
				return errors.New("invalid checkout.json")
			}
		}
		if err := r.planPendingLocked(); err != nil {
			return err
		}
		if !r.checkoutPending(r.Heads()) {
			r.target = head
		}
		return nil
	}
	return r.planLocked()
}
func readJSON(p string, v any) error {
	b, e := os.ReadFile(p)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}
func writeJSON(p string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	return atomicWrite(p, b)
}
func (r *Repo) event(level, msg string) {
	if r.hub != nil {
		r.log.Add("", level, msg)
		return
	}
	r.log.Add(r.Root, level, msg)
}
func (r *Repo) Close() {
	r.stop()
	if r.device != nil {
		r.device.unregister(r)
	}
	r.checkoutWG.Wait()
	// startLocked checks cancellation under this mutex before adding a worker.
	r.mu.Lock()
	r.mu.Unlock()
	r.workers.Wait()
	r.event("info", "Repository closed")
}
func (r *Repo) Config() Config {
	if r.hub != nil {
		s := r.hub.state.Load()
		return Config{Device: s.Name, Port: s.Port, Peers: slices.Clone(s.Peers)}
	}
	c := *r.configView.Load()
	if r.device != nil {
		r.device.state.Load().apply(r.Root, &c)
		return c
	}
	c.Peers = append([]Peer(nil), c.Peers...)
	c.Session = append([]string(nil), c.Session...)
	return c
}
func (r *Repo) saveCfg(c Config) error {
	state := registration{Config: c, Fingerprint: r.ID}
	if c.RepositoryID != "" {
		state.Peers = nil
		state.Device = ""
		state.Port = 0
		state.IdentityPEM = nil
	}
	if err := writeJSON(filepath.Join(r.Root, "repo.json"), state); err != nil {
		return err
	}
	// Commit the certificate, saved port and trusted peers together before
	// exposing the new settings or advertising the first invitation.
	if c.RepositoryID == "" && len(r.identityPEM) != 0 {
		state.IdentityPEM = r.identityPEM
		if err := writeJSON(filepath.Join(r.Root, "pairing.json"), state); err != nil {
			return err
		}
	}
	r.cfg = c
	r.configView.Store(&c)
	return nil
}
func (r *Repo) Rename(s string) error {
	if r.device != nil {
		return r.device.Rename(s)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s = strings.TrimSpace(s)
	if s == "" {
		return errors.New("enter a device name")
	}
	c := r.cfg
	c.Device = s
	return r.saveCfg(c)
}
func (r *Repo) Peer(p Peer, remove bool) error {
	if r.device != nil {
		return r.Share(p.ID, !remove)
	}
	if _, _, e := net.SplitHostPort(p.Address); e != nil {
		return e
	}
	if _, e := hex.DecodeString(p.ID); e != nil || len(p.ID) != 64 || p.ID == r.ID {
		return errors.New("invalid peer fingerprint")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.cfg
	c.Peers = nil
	for _, a := range r.cfg.Peers {
		if a.ID != p.ID {
			c.Peers = append(c.Peers, a)
		}
	}
	if remove {
		c.Session = nil
		for _, id := range r.cfg.Session {
			if id != p.ID {
				c.Session = append(c.Session, id)
			}
		}
	}
	if !remove {
		c.Peers = append(c.Peers, p)
	}
	if e := r.saveCfg(c); e != nil {
		return e
	}
	if remove {
		r.event("result", "Removed peer "+p.Label())
	} else {
		r.event("result", "Paired "+p.Label())
	}
	return nil
}
func (r *Repo) Heads() (string, string) {
	return *r.registryHead.Load(), *r.checkpoint.Load()
}
func (r *Repo) updateDrafts(fn func(map[string]Draft) error) error {
	m := map[string]Draft{}
	for k, v := range r.drafts {
		m[k] = v
	}
	if e := fn(m); e != nil {
		return e
	}
	if e := writeJSON(filepath.Join(r.Root, "review.json"), m); e != nil {
		return e
	}
	r.drafts = m
	r.draftView.Store(&m)
	r.countStaged()
	r.revision.Add(1)
	return nil
}
func (r *Repo) Add(p string, src io.Reader) error {
	if !safePath(p) {
		return errors.New("enter a relative repository path")
	}
	if r.Folder != "" {
		return r.addShared(p, src)
	}
	// Keep new legacy cache objects until their draft is durable.
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	b, n, raw, e := r.encodeEntry(p, src, r.blocks)
	if e != nil {
		return e
	}
	if raw != nil {
		if e = r.assembleLocal(n); e != nil {
			return e
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e = r.updateDrafts(func(m map[string]Draft) error { m[p] = Draft{Data: b}; return nil })
	if e == nil {
		r.event("result", "Added for review: "+p)
	}
	return e
}
func (r *Repo) Review() (out []File, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, e := r.db.Entries("HEAD")
	if e != nil {
		return nil, e
	}
	for p, d := range r.drafts {
		if !d.Remove {
			entries[p] = d.Data
		}
	}
	for p, b := range entries {
		n, blob, e := r.parseNode(p, b)
		if e != nil {
			return nil, e
		}
		f := File{p, "Note", "Committed", int64(len(b))}
		if blob {
			f.Kind = "Blob"
			f.Size = n.Size
		}
		if d, ok := r.drafts[p]; ok {
			switch {
			case d.Remove:
				f.State = "Git remove"
			case d.Staged:
				f.State = "Staged"
			default:
				f.State = "Draft"
			}
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}
func (r *Repo) Mark(paths []string, action string) error {
	if action == "Git remove" && r.Folder != "" {
		return r.RemoveTracked(paths)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, e := r.db.SelectedEntries(paths)
	if e != nil {
		return e
	}
	e = r.updateDrafts(func(m map[string]Draft) error {
		for _, p := range paths {
			d, ok := m[p]
			switch action {
			case "Stage":
				if ok {
					d.Base = entryID(entries, p)
					d.Staged = true
					m[p] = d
				}
			case "Discard":
				delete(m, p)
			case "Git remove":
				if _, ok := entries[p]; ok {
					m[p] = Draft{Remove: true, Staged: true, Base: entryID(entries, p)}
				} else {
					return fmt.Errorf("%s is not committed", p)
				}
			default:
				return errors.New("unknown review action")
			}
		}
		return nil
	})
	if e == nil {
		r.event("result", fmt.Sprintf("%s · %d selected", action, len(paths)))
		for _, p := range paths {
			r.event("detail", action+" · "+p)
		}
	}
	return e
}
func (r *Repo) commit() error {
	progress := r.progress("Commit · waiting for repository access", 5*time.Second)
	defer progress.close()
	progress.update("Commit · starting", 0, r.StagedCount(), true)
	progress.update("Commit · waiting for repository access", 0, 0, false)
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	total := r.StagedCount()
	progress.update("Commit · reading Git entries", 0, 0, false)
	entries := map[string][]byte{}
	err := r.db.Walk("HEAD", func(done, total int) {
		progress.update("Commit · reading Git entries", done, total, false)
	}, func(p string, _ gitdb.ObjectID, read func() ([]byte, error)) error {
		var b []byte
		var e error
		if r.drafts[p].Staged {
			b, e = read()
		}
		entries[p] = b
		return e
	})
	if err != nil {
		return err
	}
	var root *os.Root
	if r.Folder != "" {
		root, err = os.OpenRoot(r.Folder)
		if err != nil {
			return err
		}
		defer root.Close()
		if err = r.finishPendingRemovals(root, entries); err != nil {
			return err
		}
	}
	progress.update("Commit · validating changes", 0, total, true)
	changes := map[string]*[]byte{}
	var applied []string
	for p, d := range r.drafts {
		if !d.Staged {
			continue
		}
		if root != nil && !d.Remove && !d.Submitted {
			n, blob, err := r.parseNode(p, d.Data)
			if err != nil {
				return err
			}
			if blob {
				if err := r.readShared(root, p, n, io.Discard); err != nil {
					return fmt.Errorf("%w. Review and stage %s again", err, p)
				}
			}
		}
		current, exists := entries[p]
		applied = append(applied, p)
		progress.update("Commit · validating changes", len(applied), total, false)
		if d.Remove && !exists || !d.Remove && exists && bytes.Equal(current, d.Data) {
			continue
		}
		if entryID(entries, p) != d.Base {
			return fmt.Errorf("%s changed after review; review and stage it again", p)
		}
		if d.Remove {
			changes[p] = nil
		} else {
			data := d.Data
			changes[p] = &data
		}
	}
	// A Git path cannot also be a parent directory. Reject the whole review
	// before changing the index so insertion order cannot drop another file.
	for p, v := range changes {
		if v == nil {
			delete(entries, p)
		} else {
			entries[p] = *v
		}
	}
	for p := range entries {
		for parent := filepath.Dir(p); parent != "."; parent = filepath.Dir(parent) {
			if _, ok := entries[parent]; ok {
				return fmt.Errorf("%s is already a file", parent)
			}
		}
	}
	progress.update("Commit · preparing Git index", 0, 0, false)
	if e := r.db.CommitProgress(changes, r.Config().Device, func(done, total int) {
		if total > 0 {
			progress.update("Commit · writing Git objects", done, total, done == 0 || done == total)
		}
		if done == total {
			progress.update("Commit · creating commit", 0, 0, true)
		}
	}); e != nil {
		return e
	}
	h, e := r.db.Ref("HEAD")
	if e != nil {
		return e
	}
	r.registryHead.Store(&h)
	progress.update("Commit · saving local state", 0, 0, false)
	if r.Folder != "" {
		baseline, err := r.checkoutBaseline()
		if err != nil {
			return err
		}
		// The user already owns the working bytes. A local commit only changes
		// the index, even if an external editor changed the file after staging.
		if err = r.recordStaged(baseline, entries, r.drafts); err != nil {
			return err
		}
		if err = r.saveBaseline(baseline); err != nil {
			return err
		}
	}
	if e := r.updateDrafts(func(m map[string]Draft) error {
		for _, p := range applied {
			delete(m, p)
		}
		return nil
	}); e != nil {
		return e
	}
	r.event("result", fmt.Sprintf("Committed %d paths · %.8s · %s", len(changes), h, time.Since(progress.start).Round(time.Millisecond)))
	for p, data := range changes {
		if data == nil {
			r.event("detail", fmt.Sprintf("Committed Git removal · %s · %.8s", p, h))
		}
	}
	progress.update("Updating transfer status", 0, 0, true)
	return r.planLocked()
}
func (r *Repo) Read(p string, w io.Writer) error {
	r.mu.Lock()
	entries, e := r.db.SelectedEntries([]string{p})
	b, ok := entries[p]
	if d, yes := r.drafts[p]; yes && !d.Remove {
		b = d.Data
		ok = true
	}
	r.mu.Unlock()
	if e != nil {
		return e
	}
	if !ok {
		return errors.New("file not found")
	}
	n, blob, e := r.parseNode(p, b)
	if e != nil {
		return e
	}
	if !blob {
		_, e = w.Write(b)
		return e
	}
	if r.Folder != "" {
		root, err := os.OpenRoot(r.Folder)
		if err != nil {
			return err
		}
		defer root.Close()
		return r.readShared(root, p, n, w)
	}
	f, e := os.Open(filepath.Join(r.store, "files", n.SHA256))
	if e != nil {
		return e
	}
	defer f.Close()
	_, e = io.Copy(w, f)
	return e
}
func RandomID() string { var id [12]byte; rand.Read(id[:]); return hex.EncodeToString(id[:]) }

func entryID(files map[string][]byte, p string) string {
	b, ok := files[p]
	if !ok {
		return ""
	}
	return digest(b)
}
func (r *Repo) Revision() uint64 { return r.revision.Load() }

func (r *Repo) StagedCount() int { return int(r.staged.Load()) }

func (r *Repo) countStaged() {
	var n int64
	for _, d := range r.drafts {
		if d.Staged {
			n++
		}
	}
	r.staged.Store(n)
}
