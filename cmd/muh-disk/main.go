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

const usage = `muh-disk [options] COMMAND [args]
  init                       Create a repository in the working folder
  status [directory]         Show HEAD, checkpoint and file states
  stage [path ...]           Submit named files (all changes if omitted)
  remove|restore|unstage|discard PATH ...
                             Submit the specified review action
  commit                     Commit submitted changes locally
  invite | peers             Print the local invitation or saved peers
  pair NAME INVITATION       Save a peer with matching MIME rules
  unpair ID                  Remove a saved peer by fingerprint
  sync [peer ID ...]         Sync selected peers (all saved peers if omitted)
  resolve ID local|peer      Sync one peer and resolve conflicts using that side
  serve                      Listen until interrupted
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
	folder := flag.String("repo", ".", "working folder")
	addr := flag.String("listen", "127.0.0.1", "local IP address for peer connections")
	mime := flag.String("mime", replica.DefaultMIMERules, "blob MIME rules for init")
	flag.Usage = func() { fmt.Fprintln(flag.CommandLine.Output(), usage); flag.PrintDefaults() }
	flag.Parse()
	args := flag.Args()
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
	path, err := filepath.Abs(*folder)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(*addr)
	if err != nil {
		return err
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
	for _, pair := range [][2]string{{private, shared}, {shared, private}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err != nil || filepath.IsLocal(rel) {
			return errors.New("private state and the shared folder must be in separate directories")
		}
	}
	root := filepath.Join(private, fmt.Sprintf("%x", sha256.Sum256([]byte(shared))))
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(root, "cli.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("repository is in use: %w", err)
	}
	var rules *string
	if cmd == "init" {
		if len(args) != 0 {
			return errors.New("init takes no arguments")
		}
		rules = mime
	}
	var journal replica.Journal
	if err = journal.StartDisk(filepath.Join(root, "logs")); err != nil {
		return err
	}
	defer journal.CloseDisk()
	r, err := replica.OpenLinuxFolder(root, path, ip, rules, &journal)
	if err != nil {
		return err
	}
	defer r.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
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
	case "init", "commit", "serve", "invite", "peers", "archive", "gc":
		if len(args) != 0 {
			return fmt.Errorf("%s takes no arguments", cmd)
		}
	}
	switch cmd {
	case "init":
		host, err := os.Hostname()
		if err != nil {
			return err
		}
		return r.Rename(host)
	case "serve", "invite":
		invite, why := r.Invitation()
		if invite == "" {
			return errors.New(why)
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
		return r.PairInvitation(args[0], args[1])
	case "peers":
		for _, p := range r.Config().Peers {
			fmt.Printf("%s\t%s\n", p.ID, p.Label())
		}
		return nil
	case "unpair":
		if len(args) != 1 {
			return errors.New("unpair ID")
		}
		for _, p := range r.Config().Peers {
			if p.ID == args[0] {
				return r.Peer(p, true)
			}
		}
		return errors.New("unknown peer ID")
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
			return errors.New("pair a peer first")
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
