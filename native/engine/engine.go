// Package engine coordinates the per-repository metadata queue and user-requested transfers.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
	"github.com/UberDever/muh-disk/native/internal/atomicfile"
	"github.com/UberDever/muh-disk/native/internal/metadataformat"
	"golang.org/x/sync/errgroup"
)

const DefaultPort = 4771

const localStateVersion = 1

var ErrDetached = errors.New("repository is detached; create it again at this path to re-enroll")

type Job struct {
	Metadata      string    `json:"-"` // Display-only operation, derived from the repo's saved work.
	RetryAt       time.Time `json:"-"`
	Scheduled     bool      `json:",omitempty"`
	ReceivedBytes int64     `json:"-"`
	TransferPhase string    `json:"-"`
	ACKKnown      bool      `json:",omitempty"`
	Acknowledged  bool
	Path, CID     string
	Size          int64
	State, Error  string
}
type LocalFile = catalog.LocalFile

type Status struct {
	MetadataFormat string
	Schedule       ScheduleStatus
	LocalFiles     []LocalFile
	Rules          catalog.Rules
	Name, Root, ID string
	Port           int
	Invitations    []string
	Peers          []content.Peer
	ConflictPeer   content.Peer
	Blobs          []catalog.Blob
	Jobs           []Job
	Pending        []string
	Receipts       []catalog.Receipt
	LastError      string
}
type record struct {
	Schedule            ScheduleStatus
	StagesMigrated      bool
	Version             int
	Name                string
	Port                int
	Detached            bool
	Rules               catalog.Rules
	Peers               []content.Peer
	BackgroundCommit    bool          `json:",omitempty"`
	Requests            []WorkRequest `json:",omitempty"`
	RetryConflict       string        `json:",omitempty"`
	MetadataFailures    int           `json:",omitempty"`
	MetadataRetryAt     time.Time     `json:",omitzero"`
	Fetch, Commit, Push bool
	Conflict, LastError string
	Published           content.Tip
	Sent                map[string]string
	Incoming            map[string]content.Tip
	ReviewIncoming      map[string]string `json:",omitempty"`
	Applied             map[string]string
	Jobs                []Job
}

// clone keeps previously published records immutable while a writer prepares a checkpoint.
func (s record) clone() record {
	s.Peers = slices.Clone(s.Peers)
	s.Jobs = slices.Clone(s.Jobs)
	s.Requests = slices.Clone(s.Requests)
	for i := range s.Requests {
		s.Requests[i] = s.Requests[i].clone()
	}
	s.Sent = maps.Clone(s.Sent)
	s.Incoming = maps.Clone(s.Incoming)
	s.ReviewIncoming = maps.Clone(s.ReviewIncoming)
	s.Applied = maps.Clone(s.Applied)
	return s
}

type Engine struct {
	scanCache       catalog.ScanCache
	scheduleWake    func()
	scheduleMu      sync.Mutex
	scheduleClock   func() time.Time
	scheduleCancel  context.CancelFunc
	retrySchedule   time.Time
	root, statePath string
	identity        repoIdentity
	node            *content.Node
	stateWrite      sync.Mutex
	closed          bool           // guarded by stateWrite
	transfers       sync.WaitGroup // admitted under serial, including transfers running outside it
	mu              sync.Mutex
	state           record
	serial          chan struct{}
	activeJobs      map[string]*transferAttempt
	pulls           map[*pullBatch]struct{}
	progress        map[string]transferProgress
	serviceCtx      context.Context
	stop            context.CancelFunc
}

func atomicRecord(path string, v record) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Replace(path, data)
}
func location(root string) (string, string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", err
	}
	gitdir := filepath.Join(abs, ".git")
	for _, path := range []string{gitdir, filepath.Join(gitdir, "muh-disk-native")} {
		st, err := os.Lstat(path)
		if path != gitdir && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", "", err
		}
		if !st.IsDir() {
			return "", "", fmt.Errorf("%s must be a directory", path)
		}
	}
	return abs, filepath.Join(gitdir, "muh-disk-native", "state.json"), nil
}
func readRecord(path string) (record, error) {
	var s record
	st, err := os.Lstat(path)
	if err != nil {
		return s, err
	}
	if !st.Mode().IsRegular() {
		return s, errors.New("invalid repository state file")
	}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err == nil && s.Version != localStateVersion {
		err = fmt.Errorf("unsupported local state version %d (this app reads %d)", s.Version, localStateVersion)
	}
	return s, err
}
func Create(root, name string, port int) error {
	return CreateWithTTL(root, name, port, "full")
}

// CreateWithTTL sets the local retention policy only when first enrolling a repository.
func CreateWithTTL(root, name string, port int, ttl string) error {
	return CreateWithRegistry(root, name, port, ttl, nil)
}

// CreateWithRegistry enrolls a worktree and persists its local TCP port. The
// caller serializes enrollment through registration in its device path list.
// A zero port selects the first free candidate starting at DefaultPort.
func CreateWithRegistry(root, name string, port int, ttl string, registered []string) error {
	duration, err := parseTTL(ttl)
	if err != nil {
		return err
	}
	if strings.TrimSpace(root) == "" {
		return errors.New("choose a repository directory")
	}
	if port < 0 || port > 65535 {
		return errors.New("port must be 1–65535")
	}
	// A repo starts at an explicit root; never accidentally enroll inside a parent's checkout.
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	for parent := filepath.Dir(abs); ; parent = filepath.Dir(parent) {
		marker := filepath.Join(parent, ".git")
		st, statErr := os.Lstat(marker)
		_, headErr := os.Stat(filepath.Join(marker, "HEAD"))
		if statErr == nil && (st.Mode().IsRegular() || headErr == nil) {
			return errors.New("select the repository root, not a nested directory")
		}
		if parent == filepath.Dir(parent) {
			break
		}
	}
	if fi, e := os.Lstat(filepath.Join(abs, ".git")); e == nil && !fi.IsDir() {
		return errors.New("a native repository requires a local .git directory")
	}
	if _, err := os.Stat(filepath.Join(abs, ".git", "muh-disk")); err == nil {
		return errors.New("unsupported repository layout in .git/muh-disk: choose a new worktree and copy your files into it")
	}
	if existingRoot, statePath, err := location(abs); err == nil {
		previous, err := readRecord(statePath)
		if err == nil {
			if port != 0 && port != previous.Port {
				return fmt.Errorf("this repo already uses port %d; change the port explicitly in repository settings", previous.Port)
			}
			if !previous.Detached {
				return nil
			}
			// Re-enrollment keeps the saved port. Check it is still available.
			ln, err := reservePort(existingRoot, previous.Port, registered)
			if err != nil {
				return err
			}
			defer ln.Close()
			previous.Detached = false
			return atomicRecord(statePath, previous)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	ln, err := reservePort("", port, registered)
	if err != nil {
		return err
	}
	defer ln.Close()
	port = ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(abs, 0755); err != nil {
		return err
	}
	if err := gitstore.Init(abs); err != nil {
		return err
	}
	abs, path, err := location(abs)
	if err != nil {
		return err
	}
	if name == "" {
		name = filepath.Base(abs)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	n, err := content.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	n.Close()
	rules := catalog.DefaultRules()
	rules.OriginalTTL = duration
	return atomicRecord(path, record{Version: localStateVersion, StagesMigrated: true, Name: name, Port: port, Rules: rules})
}
func Open(root string) (*Engine, error) {
	root, path, err := location(root)
	if err != nil {
		return nil, err
	}
	identity, err := captureIdentity(root, path)
	if err != nil {
		return nil, fmt.Errorf("open native repo (use repo create first): %w", err)
	}
	s, err := readRecord(path)
	if err != nil {
		return nil, fmt.Errorf("open native repo (use repo create first): %w", err)
	}
	if s.Detached {
		return nil, ErrDetached
	}
	if err := gitstore.Open(root); err != nil {
		return nil, err
	}
	if err := catalog.RecoverReviewed(root); err != nil {
		return nil, fmt.Errorf("recover reviewed changes: %w", err)
	}
	n, err := content.Open(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	e := &Engine{root: root, statePath: path, identity: identity, node: n, state: s, serial: make(chan struct{}, 1), activeJobs: map[string]*transferAttempt{}, pulls: map[*pullBatch]struct{}{}, progress: map[string]transferProgress{}, serviceCtx: ctx, stop: stop}
	n.SetPeerNames(func() string { return e.view().Name }, e.rememberPeerName)
	if err = e.CheckIdentity(); err != nil {
		e.Close()
		return nil, err
	}
	if err = e.migrateStages(ctx); err != nil {
		e.Close()
		return nil, fmt.Errorf("open previous staging data: %w", err)
	}
	return e, nil
}

var errRepoClosed = errors.New("repo closed")

func (e *Engine) Close() error {
	e.stop()
	// Finish any checkpoint already in progress before retiring this writer.
	e.stateWrite.Lock()
	e.closed = true
	e.stateWrite.Unlock()

	// Drain admitted work before another engine takes ownership of this worktree.
	e.serial <- struct{}{}
	defer e.unlock()
	e.transfers.Wait()
	e.node.Close()
	return nil
}

// update replaces the in-memory view only after the new state has reached disk.
func (e *Engine) update(fn func(*record)) error {
	e.stateWrite.Lock()
	defer e.stateWrite.Unlock()
	before := e.view()
	if before.Detached {
		return ErrDetached
	}
	if e.closed {
		return errRepoClosed
	}
	s := before.clone()
	fn(&s)
	if reflect.DeepEqual(s, before) {
		return nil
	}
	if err := e.CheckIdentity(); err != nil {
		return err
	}
	if err := atomicRecord(e.statePath, s); err != nil {
		return err
	}
	e.mu.Lock()
	e.state = s
	e.mu.Unlock()
	return nil
}

// Names are optional display hints. Only an existing pairing may be updated.
func (e *Engine) rememberPeerName(id, name string) {
	for _, p := range e.view().Peers {
		if p.ID == id && p.Name != name {
			// A later metadata contact retries a failed cache write.
			_ = e.update(func(s *record) {
				for i := range s.Peers {
					if s.Peers[i].ID == id {
						s.Peers[i].Name = name
						break
					}
				}
			})
			return
		}
	}
}

// RefreshPeerNames is an explicit, time-bounded management lookup. It never
// queues metadata work or alters trust when the endpoint has a different key.
func (e *Engine) RefreshPeerNames(parent context.Context) {
	ctx, finish := e.untilClose(parent)
	defer finish()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var probes errgroup.Group
	probes.SetLimit(8)
	for _, peer := range e.view().Peers {
		if ctx.Err() != nil {
			break
		}
		probes.Go(func() error { e.node.RefreshPeerName(ctx, peer); return nil })
	}
	probes.Wait()
}

func (s record) peerByID(id string) content.Peer {
	for _, p := range s.Peers {
		if p.ID == id {
			return p
		}
	}
	return content.Peer{ID: id}
}

// Older releases saved network diagnostics as text, including endpoint URLs.
func (s record) displayError(message string) string {
	if message == "" {
		return ""
	}
	for _, peer := range s.Peers {
		if peer.Address == "" || !strings.Contains(message, peer.Address) {
			continue
		}
		name := peer.Label()
		message = strings.NewReplacer(name+" ("+peer.Address+")", name, peer.Address, name).Replace(message)
	}
	return message
}

// State records are immutable after publication by update.
func (e *Engine) view() record { e.mu.Lock(); defer e.mu.Unlock(); return e.state }

// Merge operation cancellation with this engine's lifetime, including shutdown
// during a long scan or network call that already holds the repository lock.
func (e *Engine) untilClose(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(e.serviceCtx, cancel)
	return ctx, func() { stop(); cancel() }
}

func (e *Engine) commandReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.serviceCtx.Err() != nil {
		if e.view().Detached {
			return ErrDetached
		}
		return errRepoClosed
	}
	return e.CheckIdentity()
}

func (e *Engine) lock(ctx context.Context) error {
	select {
	case e.serial <- struct{}{}:
		if err := e.commandReady(ctx); err != nil {
			e.unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-e.serviceCtx.Done():
		return errRepoClosed
	}
}
func (e *Engine) unlock() { <-e.serial }
func (e *Engine) invitations(port int) []string {
	ips, _ := net.InterfaceAddrs()
	var a []string
	for _, ip := range ips {
		p, ok := ip.(*net.IPNet)
		if !ok || p.IP.IsLoopback() || p.IP.IsLinkLocalUnicast() || p.IP.IsUnspecified() {
			continue
		}
		a = append(a, net.JoinHostPort(p.IP.String(), fmt.Sprint(port))+"#"+e.node.ID())
	}
	sort.Strings(a)
	return slices.Compact(a)
}
func (e *Engine) Snapshot() (Status, error) { return e.snapshot(true) }

func (e *Engine) snapshot(includeReceipts bool) (Status, error) {
	if err := e.CheckIdentity(); err != nil {
		return Status{}, err
	}
	s := e.view()
	v := Status{MetadataFormat: metadataformat.Current, Schedule: e.ScheduleStatus(), Rules: s.Rules, Name: s.Name, Root: e.root, Port: s.Port, ID: e.node.ID(), Invitations: e.invitations(s.Port), Peers: slices.Clone(s.Peers), Jobs: e.TransferJobs(), LastError: s.displayError(s.LastError)}
	for _, peer := range s.Peers {
		if tip := s.Incoming[peer.ID]; tip.Commit != "" && tip.Commit != s.Applied[peer.ID] {
			if s.ReviewIncoming[peer.ID] == tip.Commit {
				v.Pending = append(v.Pending, "review incoming metadata from "+peer.Label()+" with repo fetch")
			} else {
				v.Pending = append(v.Pending, "incoming metadata from "+peer.Label())
			}
		}
	}
	for _, request := range s.Requests {
		v.Pending = append(v.Pending, "queued "+request.Action)
	}
	v.Pending = append(v.Pending, s.metadataSteps()...)
	if s.Conflict != "" {
		v.ConflictPeer = s.peerByID(s.Conflict)
		v.Pending = append(v.Pending, "resolve conflict with "+v.ConflictPeer.Label())
	}
	var err error
	if v.Blobs, err = catalog.List(e.root); err != nil {
		return v, err
	}
	if v.LocalFiles, err = catalog.LocalFiles(e.root); err != nil {
		return v, err
	}
	if includeReceipts {
		v.Receipts, err = catalog.Receipts(e.root)
	}
	return v, err
}

// Listen binds the saved port. The caller owns the listener until it passes
// it to ServeListener. A bind error leaves the repository settings intact.
func (e *Engine) Listen(ctx context.Context) (net.Listener, error) {
	if err := e.CheckIdentity(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := e.serviceCtx.Err(); err != nil {
		return nil, err
	}
	port := e.view().Port
	var config net.ListenConfig
	ln, err := config.Listen(ctx, "tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, fmt.Errorf("listen for repository %s on port %d: %w", e.root, port, err)
	}
	return ln, nil
}

func (e *Engine) Serve(ctx context.Context) error {
	ln, err := e.Listen(ctx)
	if err != nil {
		return err
	}
	return e.ServeListener(ctx, ln)
}

// ServeListener takes ownership of ln and closes it on shutdown. Cancelling
// ctx or closing the engine ends this repository's server.
func (e *Engine) ServeListener(ctx context.Context, ln net.Listener) error {
	ctx, cancel := e.untilClose(ctx)
	defer cancel()
	return e.node.Serve(ctx, ln, content.Hooks{
		Allow: func(id string) bool {
			s := e.view()
			return !s.Detached && slices.ContainsFunc(s.Peers, func(p content.Peer) bool { return p.ID == id }) && e.CheckIdentity() == nil
		},
		Head: func(context.Context) (content.Tip, error) { return e.view().Published, nil },
		Announce: func(_ context.Context, id string, t content.Tip) error {
			err := e.update(func(s *record) {
				if s.Incoming == nil {
					s.Incoming = map[string]content.Tip{}
				}
				s.Incoming[id] = t
			})
			if err == nil {
				e.notifyScheduledArrival(t)
			}
			return err
		},
	})
}
