//go:build linux && !android

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

var versionName = "development"

const usage = `muh-disk [options] COMMAND [args]
  version                    Print the installed CLI version (also --version)
  update                     Download and verify the latest Linux archive in the current directory
  init                       Create a repository in the working folder
  status [directory]         Show HEAD, checkpoint and file states
  stage [path ...]           Submit named files (all changes if omitted)
  remove|restore|unstage|discard PATH ...
                             Submit the specified review action
  commit                     Commit submitted changes locally
  invite | devices           Show this device invitation or address book
  name NAME                  Set this device's name
  pair NAME INVITATION       Pair a device without granting access
  unpair ID                  Revoke a device across all repositories
  peers                      Show devices authorized for this repository
  share ID | unshare ID      Grant or revoke access to this repository
  offers [NAME|ID]           List shares from one device or all paired devices
  accept NAME|ID REPO_ID     Create a replica in -repo and sync
  sync [peer ID ...]         Sync selected peers (all saved peers if omitted)
  resolve ID local|peer      Sync one peer and resolve conflicts using that side
  serve                      Serve all registered repositories until interrupted
  gc                         Collect unused local data
  archive-set FOLDER DAYS    Set the local residence limit
  archive                    Run the saved archive rule`

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	version := flag.Bool("version", false, "print the installed CLI version and exit")
	folder := flag.String("repo", ".", "working folder")
	addr := flag.String("listen", "", "local IP for listening and dialing (default: listen on loopback, use Linux routing for outgoing connections)")
	mime := flag.String("mime", replica.DefaultMIMERules, "blob MIME rules for init")
	flag.Usage = func() { fmt.Fprintln(flag.CommandLine.Output(), usage); flag.PrintDefaults() }
	flag.Parse()
	args := flag.Args()
	if *version || (len(args) == 1 && args[0] == "version") {
		fmt.Println("muh-disk", versionName)
		return nil
	}
	if len(args) > 0 && args[0] == "version" {
		return errors.New("version takes no arguments")
	}
	if len(args) == 0 {
		flag.Usage()
		return errors.New("choose a command")
	}
	cmd, args := args[0], args[1:]
	if cmd == "help" {
		flag.Usage()
		return nil
	}
	var optionErr error
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "mime" && cmd != "init" {
			optionErr = errors.New("-mime applies only to init")
		}
	})
	if optionErr != nil {
		return optionErr
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if cmd == "update" {
		if len(args) != 0 {
			return errors.New("update takes no arguments")
		}
		path, err := downloadUpdate(ctx, nil)
		if err != nil {
			return err
		}
		fmt.Println("Verified SHA-256 and saved", path)
		return nil
	}
	path, err := filepath.Abs(*folder)
	if err != nil {
		return err
	}
	var ip netip.Addr
	if *addr != "" {
		ip, err = netip.ParseAddr(*addr)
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
	shared, err := canonical(path)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(private, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(private, "cli.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("device in use: %w", err)
	}
	var journal replica.Journal
	if err = journal.StartDisk(filepath.Join(private, "logs")); err != nil {
		return err
	}
	defer journal.CloseDisk()
	d, err := replica.OpenLinuxDevice(private, ip, &journal)
	if err != nil {
		return err
	}
	defer d.Close()

	switch cmd {
	case "devices", "invite", "serve":
		if len(args) != 0 {
			return fmt.Errorf("%s takes no arguments", cmd)
		}
		if cmd == "devices" {
			for _, p := range d.Peers() {
				fmt.Printf("%s\t%s\n", p.ID, p.Label())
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
			for root, cfg := range regs {
				r, err := d.OpenFolder(root, cfg.Folder, false, nil)
				if err != nil {
					return fmt.Errorf("open %s: %w", cfg.Folder, err)
				}
				defer r.Close()
			}
		}
		fmt.Println(invite)
		if cmd == "serve" {
			<-ctx.Done()
		}
		return nil
	case "pair":
		if len(args) != 2 {
			return errors.New("pair NAME INVITATION")
		}
		return d.Pair(args[0], args[1])
	case "offers":
		return listOffers(ctx, d.Peers(), args, d.Offers, os.Stdout, os.Stderr)
	case "name", "unpair":
		if len(args) != 1 {
			return fmt.Errorf("%s requires one argument", cmd)
		}
		if cmd == "name" {
			return d.Rename(args[0])
		}
		return d.Unpair(args[0])
	}
	for _, pair := range [][2]string{{private, shared}, {shared, private}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err != nil || filepath.IsLocal(rel) {
			return errors.New("private state and the shared folder must be in separate directories")
		}
	}
	root := filepath.Join(private, fmt.Sprintf("%x", sha256.Sum256([]byte(shared))))
	if cmd == "accept" {
		if len(args) != 2 {
			return errors.New("usage: muh-disk accept NAME|ID REPO_ID")
		}
		peer, err := pairedDevice(d.Peers(), args[0])
		if err != nil {
			return err
		}
		offers, err := d.Offers(ctx, peer.ID)
		if err != nil {
			return err
		}
		for _, o := range offers {
			if o.ID == args[1] {
				r, err := d.Accept(root, shared, peer.ID, o)
				if err != nil {
					return err
				}
				defer r.Close()
				return command(ctx, r, "sync", nil)
			}
		}
		return errors.New("repository is not offered")
	}
	var rules *string
	if cmd == "init" {
		if len(args) != 0 {
			return errors.New("init takes no arguments")
		}
		rules = mime
	} else if _, err := os.Stat(filepath.Join(shared, ".muh-disk", "registry.git", "HEAD")); err != nil {
		return fmt.Errorf("open registry: %w", err)
	}
	r, err := d.OpenFolder(root, shared, false, rules)
	if err != nil {
		return err
	}
	defer r.Close()
	return command(ctx, r, cmd, args)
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
	case "init", "commit", "peers", "archive", "gc":
		if len(args) != 0 {
			return fmt.Errorf("%s takes no arguments", cmd)
		}
	}
	switch cmd {
	case "init":
		return nil
	case "share", "unshare":
		if len(args) != 1 {
			return fmt.Errorf("%s DEVICE_ID", cmd)
		}
		return r.Share(args[0], cmd == "share")
	case "peers":
		for _, p := range r.Config().Peers {
			fmt.Printf("%s\t%s\n", p.ID, p.Label())
		}
		return nil
	case "status":
		dir := ""
		if len(args) > 1 {
			return errors.New("status [directory]")
		}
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
			if len(args) == 0 {
				return fmt.Errorf("%s requires a path", cmd)
			}
			action := strings.ToUpper(cmd[:1]) + cmd[1:]
			if err := r.SelectFiles(args, action); err != nil {
				return err
			}
		}
		return r.SubmitSelection()
	case "commit":
		return r.CommitSync(nil)
	case "sync", "resolve":
		side := 0
		if cmd == "resolve" {
			if len(args) != 2 || (args[1] != "local" && args[1] != "peer") {
				return errors.New("resolve PEER_ID local|peer")
			}
			side = 1
			if args[1] == "peer" {
				side = 2
			}
			args = args[:1]
		}
		peers := r.Config().Peers
		if len(args) > 0 {
			var selected []replica.Peer
			for _, id := range args {
				i := slices.IndexFunc(peers, func(p replica.Peer) bool { return p.ID == id })
				if i < 0 {
					return fmt.Errorf("unknown peer %s", id)
				}
				if !slices.Contains(selected, peers[i]) {
					selected = append(selected, peers[i])
				}
			}
			peers = selected
		}
		if len(peers) == 0 {
			return errors.New("share this repository with a paired device first")
		}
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
	case "gc":
		return r.CollectGarbage()
	case "archive-set":
		if len(args) != 2 {
			return errors.New("archive-set FOLDER DAYS")
		}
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
