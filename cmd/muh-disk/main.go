//go:build linux && !android

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

var versionName = "development"

func main() {
	if err := run(); err != nil {
		if _, logged := err.(loggedError); !logged {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
func run() (result error) {
	opt, err := parseCLI(os.Args[1:])
	if err != nil {
		return err
	}
	if opt.output != "" {
		fmt.Print(opt.output)
		return nil
	}
	cmd, args := opt.cmd, opt.args
	if cmd == "version" {
		fmt.Println("muh-disk", versionName)
		return nil
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if cmd == "update" {
		path, err := downloadUpdate(ctx, nil)
		if err != nil {
			return err
		}
		fmt.Println("Verified SHA-256 and saved", path)
		return nil
	}
	path, err := filepath.Abs(opt.folder)
	if err != nil {
		return err
	}
	var ip netip.Addr
	if opt.addr != "" {
		ip, err = netip.ParseAddr(opt.addr)
		if err != nil {
			return err
		}
	}
	// Keep the private key and mutable device state outside the shared folder.
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		state = filepath.Join(home, ".local", "state")
	}
	private, err := canonical(filepath.Join(state, "muh-disk"))
	if err != nil {
		return err
	}
	// Deinit targets the saved path even if it is now missing, inaccessible
	// or a symlink to a different registered repository.
	shared := path
	if cmd != "deinit" {
		shared, err = canonical(path)
		if err != nil {
			return err
		}
	}
	if err = os.MkdirAll(private, 0700); err != nil {
		return err
	}
	root := filepath.Join(private, fmt.Sprintf("%x", sha256.Sum256([]byte(shared))))
	if cmd == "log-show" || cmd == "log-export" {
		if opt.device {
			root = ""
		}
		return savedLogs(private, root, opt)
	}
	if cmd == "repos" {
		regs, _, err := replica.ReadRegistrations(private)
		if err != nil {
			return err
		}
		var lines []string
		for _, cfg := range regs {
			lines = append(lines, fmt.Sprintf("%s\t%s\t%s", cfg.Name, cfg.Folder, cfg.RepositoryID))
		}
		if len(lines) == 0 {
			fmt.Println("No attached repositories.")
		}
		slices.Sort(lines)
		for _, line := range lines {
			fmt.Println(line)
		}
		return nil
	}
	lock, err := os.OpenFile(filepath.Join(private, "cli.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) && strings.HasPrefix(cmd, "transfer-") {
			return liveTransfer(ctx, private, shared, opt)
		}
		if errors.Is(err, syscall.EWOULDBLOCK) && cmd == "deinit" {
			return errors.New("device in use. Stop muh-disk serve or wait for the active command before unregistering a repository")
		}
		return fmt.Errorf("device in use: %w", err)
	}
	if strings.HasPrefix(cmd, "transfer-") && !(cmd == "transfer-retry" && opt.all) {
		if cmd == "transfer-list" || cmd == "transfer-watch" {
			fmt.Println("No active transfers. Use muh-disk transfer retry --all to resume pending checkout.")
			return nil
		}
		return errors.New("no active transfer session. Use muh-disk transfer retry --all to resume pending checkout")
	}
	var journal replica.Journal
	var serving sync.Map
	journal.Output = func(e replica.Event) {
		if folder, ok := serving.Load(e.Repo); ok {
			if msg, visible := e.Display(opt.verbose); visible {
				e.Message = fmt.Sprintf("%s · %s", folder, msg)
				e.Summary = ""
				printEvent(os.Stderr, e, true)
			}
			return
		}
		printEvent(os.Stderr, e, opt.verbose)
	}
	scope := ""
	if opt.group == "repo" || opt.group == "transfer" || cmd == "archive-set" {
		scope = root
	}

	if err = journal.StartDisk(filepath.Join(private, "logs")); err != nil {
		return err
	}
	defer func() {
		if result != nil {
			if strings.Contains(result.Error(), "remote error: tls: bad certificate") {
				journal.Add(scope, "warning", "Peer rejected the certificate. Pair both ways and check this computer’s invitation on the other device.")
			}
			journal.AddError(scope, result)
			result = loggedError{result}
		}
		if closeErr := journal.CloseDisk(); closeErr != nil {
			fmt.Fprintln(os.Stderr, "Could not save logs:", closeErr)
		}
	}()
	// Do not open the device or working tree. Opening a repository can
	// start checkout and requires a registry at the original location.
	if cmd == "deinit" {
		attached, inactive, err := replica.ReadRegistrations(private)
		if err != nil {
			return err
		}
		if attached[root].Folder != shared && inactive[root].Folder != shared {
			return fmt.Errorf("no repository registered at %s. Run muh-disk repo list for saved paths", shared)
		}
		if err := replica.ForgetRegistration(private, root); err != nil {
			return fmt.Errorf("unregister %s: %w", shared, err)
		}
		journal.Add(root, "result", "Unregistered "+shared+" · files and Git history kept")
		return nil
	}
	// Local commands do not need an externally reachable listener.
	autoLAN := cmd == "invite" || cmd == "serve" || cmd == "sync" || cmd == "resolve" || cmd == "accept" || cmd == "transfer-retry"
	d, err := replica.OpenLinuxDevice(private, ip, autoLAN, &journal)
	if err != nil {
		return err
	}
	defer d.Close()

	switch cmd {
	case "settings-show":
		fmt.Printf("Device\t%s\nState\t%s\n", d.Name(), private)
		return nil
	case "devices", "invite", "serve":
		if cmd == "devices" {
			peers := d.Peers()
			if len(peers) == 0 {
				fmt.Println("No paired devices. Use muh-disk peer pair NAME INVITATION.")
			}
			for _, p := range peers {
				fmt.Printf("%s\t%s\n", p.Label(), p.ID)
			}
			return nil
		}
		invite, why := d.Invitation()
		if invite == "" {
			return errors.New(why)
		}
		if cmd == "serve" {
			regs, _, err := replica.ReadRegistrations(private)
			if err != nil {
				return err
			}
			active := make(map[string]*replica.Repo)
			for root, cfg := range regs {
				serving.Store(root, cfg.Folder)
				r, err := d.OpenFolder(root, cfg.Folder, false, nil)
				if errors.Is(err, os.ErrNotExist) {
					// A missing mount or removed registry must not take other
					// repositories offline. Leave its registration for restart.
					journal.Add("", "warning", fmt.Sprintf("Skipping %s · %v. Restart serve after restoring the repository.", cfg.Folder, err))
					continue
				}
				if err != nil {
					return fmt.Errorf("open %s: %w", cfg.Folder, err)
				}
				defer r.Close()
				active[cfg.Folder] = r
			}
			stop, err := serveTransfers(private, active)
			if err != nil {
				return err
			}
			defer stop()
		}
		fmt.Println(invite)
		if cmd == "serve" {
			journal.Add("", "result", "Listening on "+strings.SplitN(invite, "#", 2)[0]+" · Ctrl+C to stop")
			<-ctx.Done()
		}
		return nil
	case "pair":
		if err := d.Pair(args[0], args[1]); err != nil {
			return err
		}
		journal.Add("", "result", "Saved "+args[0]+". Pair this computer on the other device too.")
		return nil
	case "offers":
		return listOffers(ctx, d.Peers(), args, d.Offers, os.Stdout, warningLog{&journal})
	case "name", "unpair":
		if cmd == "name" {
			if err := d.Rename(args[0]); err != nil {
				return err
			}
			journal.Add("", "result", "Saved device name "+d.Name())
			return nil
		}
		peer, err := pairedDevice(d.Peers(), args[0])
		if err != nil {
			return err
		}
		if err := d.Unpair(peer.ID); err != nil {
			return err
		}
		journal.Add("", "result", "Unpaired "+peer.Label())
		return nil
	}
	for _, pair := range [][2]string{{private, shared}, {shared, private}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err != nil || filepath.IsLocal(rel) {
			return errors.New("private state and the shared folder must be in separate directories")
		}
	}
	if cmd == "share" || cmd == "unshare" {
		peer, err := pairedDevice(d.Peers(), args[0])
		if err != nil {
			return err
		}
		args = []string{peer.ID}
	}
	var r *replica.Repo
	if cmd == "accept" {
		peer, err := pairedDevice(d.Peers(), args[0])
		if err != nil {
			return err
		}
		offers, err := d.Offers(ctx, peer.ID)
		if err != nil {
			return err
		}
		o, err := offeredRepo(offers, args[1])
		if err != nil {
			return err
		}
		r, err = d.Accept(root, shared, peer.ID, o)
		if err != nil {
			return err
		}
		journal.Add(root, "result", "Accepted "+o.Name+" from "+peer.Label())
		cmd, args = "sync", nil
	} else {
		var rules *string
		if cmd == "init" {
			rules = &opt.mime
		} else if _, err := os.Stat(filepath.Join(shared, ".muh-disk", "registry.git", "HEAD")); err != nil {
			return fmt.Errorf("open registry: %w", err)
		}
		r, err = d.OpenFolder(root, shared, cmd == "info", rules)
		if err != nil {
			return err
		}
	}
	defer r.Close()
	if cmd == "sync" || cmd == "resolve" || cmd == "transfer-retry" {
		stop, err := serveTransfers(private, map[string]*replica.Repo{shared: r})
		if err != nil {
			return err
		}
		defer stop()
	}
	switch cmd {
	case "init":
		journal.Add(root, "result", "Created repository "+shared)
	case "sync", "resolve":
		side := 0
		if cmd == "resolve" {
			side = 1
			if args[1] == "peer" {
				side = 2
			}
			args = args[:1]
		}
		peers, err := syncPeers(r.Config().Peers, d.Peers(), args)
		if err != nil {
			return err
		}
		journal.Add(root, "result", "Syncing "+shared)
		if err := syncRepo(ctx, r, peers, side); err != nil {
			return err
		}
		journal.Add(root, "result", "Sync complete · "+shared)
		return nil
	case "transfer-retry":
		journal.Add(root, "result", "Resuming pending checkout in "+shared)
	}
	err = command(ctx, r, cmd, args)
	if err == nil {
		switch cmd {
		case "archive-set":
			journal.Add(root, "result", "Saved archive settings")
		case "transfer-retry":
			journal.Add(root, "result", "Checkout complete · "+shared)
		}
	}
	return err
}

// Resolve an existing prefix before creating either directory. A dangling
// link is an error, even when its target could be created later.
func canonical(p string) (string, error) {
	path, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	tail := ""
	for {
		_, err := os.Lstat(path)
		if err == nil {
			base, err := filepath.EvalSymlinks(path)
			return filepath.Join(base, tail), err
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		tail = filepath.Join(filepath.Base(path), tail)
		path = filepath.Dir(path)
	}
}

func command(ctx context.Context, r *replica.Repo, cmd string, args []string) error {
	switch cmd {
	case "init":
		return nil
	case "info":
		cfg := r.Config()
		fmt.Printf("Repository\t%s\nID\t%s\nFolder\t%s\nDevice\t%s\nMIME\t%s\nArchive folder\t%s\nArchive days\t%d\n", cfg.Name, cfg.RepositoryID, cfg.Folder, cfg.Device, r.BlobRules(), cfg.ArchiveFolder, cfg.ArchiveDays)
		return nil
	case "transfer-retry":
		return r.WaitForCopies(ctx, nil)
	case "share", "unshare":
		return r.Share(args[0], cmd == "share")
	case "peers":
		peers := r.Config().Peers
		if len(peers) == 0 {
			fmt.Println("No authorized peers. Use muh-disk repo share PEER.")
		}
		for _, p := range peers {
			fmt.Printf("%s\t%s\n", p.Label(), p.ID)
		}
		return nil
	case "status":
		dir := ""
		if len(args) == 1 {
			dir = args[0]
		}
		files, err := r.Browse(dir)
		if err != nil {
			return err
		}
		head, old := r.Heads()
		fmt.Printf("HEAD %s\nOLD_HEAD %s\n", head, old)
		for _, f := range files {
			fmt.Printf("%s\t%s\n", f.State, f.Path)
		}
		return nil
	case "stage", "remove", "restore", "discard", "unstage":
		if len(args) == 0 && cmd == "stage" {
			if err := r.SelectAll(); err != nil {
				return err
			}
		} else {
			action := strings.ToUpper(cmd[:1]) + cmd[1:]
			if err := r.SelectFiles(args, action); err != nil {
				return err
			}
		}
		return r.SubmitSelection()
	case "commit":
		return r.CommitSync(nil)
	case "gc":
		return r.CollectGarbage()
	case "archive-set":
		days, err := strconv.Atoi(args[1])
		if err != nil {
			return err
		}
		return r.ConfigureArchive(args[0], days)
	case "archive":
		return r.RunArchive()
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func syncPeers(granted, paired []replica.Peer, refs []string) ([]replica.Peer, error) {
	if len(refs) == 0 {
		if len(granted) == 0 {
			return nil, errors.New("no authorized peers. Use muh-disk repo share PEER to grant access")
		}
		return granted, nil
	}
	var selected []replica.Peer
	for _, ref := range refs {
		peer, err := pairedDevice(granted, ref)
		if err != nil {
			device, lookupErr := pairedDevice(paired, ref)
			if lookupErr != nil {
				return nil, lookupErr
			}
			// A fingerprint is also a safe command argument for unusual device names.
			arg := device.ID
			if ref != "" && ref[0] != '-' && strings.Trim(ref, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") == "" {
				arg = ref
			}
			return nil, fmt.Errorf("%q is paired, but this repository is not shared with it. To grant access, run muh-disk repo share %s", ref, arg)
		}
		if !slices.Contains(selected, peer) {
			selected = append(selected, peer)
		}
	}
	return selected, nil
}

func syncRepo(ctx context.Context, r *replica.Repo, peers []replica.Peer, side int) error {
	if err := r.SyncContext(ctx, peers); err != nil {
		if side == 0 || !r.Conflict() {
			return err
		}
		if err = r.Resolve(side); err != nil {
			return err
		}
		if err = r.SyncContext(ctx, peers); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	return r.WaitForCopies(ctx, peers)
}
