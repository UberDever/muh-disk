package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/UberDever/muh-disk/blob"
	"github.com/UberDever/muh-disk/internal/disk"
)

const usage = `muh-disk manages a Git worktree and sends external blobs to its peers.

Usage: muh-disk [--repo DIRECTORY] RESOURCE COMMAND [arguments]

  repo     Create, list, inspect, update, forget, commit or sync worktrees
  peer     Manage this worktree's named local or SSH connections
  job      Queue, inspect and control this worktree's blob deliveries
  worker   Process queued deliveries once or continuously
  device   Show local identity, IP addresses and connection instructions

  muh-disk peer --help                 List commands and examples
  muh-disk repo create ~/disk           Enroll a worktree
  muh-disk --repo ~/disk peer list      List its configured connections
  muh-disk pointer FILE                 Inspect a file's SHA-256 and size
`

const repoUsage = `Manage repositories on this device. Put options before DIRECTORY.

  muh-disk repo create [options] DIRECTORY   Create or enroll a worktree
  muh-disk repo list [--porcelain]           List remembered paths
  muh-disk repo show DIRECTORY               Show settings, peers and status
  muh-disk repo update [options] DIRECTORY   Change the settings you supply
  muh-disk repo delete DIRECTORY             Forget this path on this device

Within a worktree (or with --repo DIRECTORY before repo):
  muh-disk repo changes [--sync]             Review missing or restored files
  muh-disk repo commit [--delete PATH] [--restore PATH]
                                             Commit, sync and queue blobs
  muh-disk repo sync                         Exchange Git metadata with peers

Example: muh-disk repo update --device laptop --stage=false ~/disk
Run muh-disk repo create --help for setup options. Delete removes the entry
from the local list and future daemon sweeps. Files, Git history, settings
and peer configuration stay on disk. Use create to enroll the folder again.
`

const setupUsage = `Usage: muh-disk setup [options] DIRECTORY

Enroll a new or existing Git worktree. DIRECTORY is where your files live.
Use . from the root of an existing worktree. A new worktree uses branch main.
Put options before DIRECTORY. Run setup again to update only the options you pass.
Use --stage=false or --stage false to disable staging. Use -- before a
directory named true or false when using a bare --stage flag.

Examples:
  muh-disk setup .
  muh-disk setup --device laptop --stage=false "$HOME/disk"
  muh-disk setup --git-dir "$HOME/disk.git" "$HOME/disk"

Use --git-dir only to choose a separate Git directory for a new worktree.
Use a path outside DIRECTORY. Omit it to keep Git metadata in DIRECTORY/.git.

Run muh-disk whoami to see local IPs and the peer command for this device.
To sync devices, enroll each worktree on the same Git branch. From each
worktree, run muh-disk peer create NAME TARGET for the other device. TARGET is an
absolute local path or SSH host:/absolute/worktree. For SSH, the remote
needs git and muh-disk on its SSH PATH.
Run muh-disk commit from your worktree to publish changes and queue blobs.
Run muh-disk work to process the queue once, or muh-disk daemon for ongoing
delivery. Run muh-disk status to see peers and delivery progress.

Options:
`

// Go's flag parser leaves a space-separated boolean value as a positional
// argument. Consume it before parsing so it cannot become the worktree path.
func setupArgs(fs *flag.FlagSet, args []string) []string {
	args = append([]string(nil), args...)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
			break
		}
		name, _, assigned := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		if fs.Lookup(name) == nil {
			break
		}
		if assigned || i+1 == len(args) {
			continue
		}
		if name != "stage" {
			i++
			continue
		}
		switch args[i+1] {
		case "true", "false":
			args[i] += "=" + args[i+1]
			args = append(args[:i+1], args[i+2:]...)
		}
	}
	return args
}

func main() {
	var err error
	switch {
	case filepath.Base(os.Args[0]) == "muh-disk-askpass":
		err = askpass(os.Args[1:])
	case len(os.Args) > 1 && os.Args[1] == "android-ui":
		err = runUI(os.Args[2:], os.Stdout)
	default:
		err = run(os.Args[1:], os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type paths []string

func (p *paths) String() string     { return fmt.Sprint([]string(*p)) }
func (p *paths) Set(s string) error { *p = append(*p, s); return nil }
func listLine(w io.Writer, kind, path string, machine bool) {
	if machine {
		fmt.Fprintf(w, "%s\t%s\n", kind, base64.RawURLEncoding.EncodeToString([]byte(path)))
	} else {
		fmt.Fprintf(w, "%s  %q\n", kind, path)
	}
}
func run(args []string, w io.Writer) error {
	global := flag.NewFlagSet("muh-disk", flag.ContinueOnError)
	global.SetOutput(w)
	global.Usage = func() { fmt.Fprint(w, usage) }
	dir := global.String("repo", ".", "worktree")
	if e := global.Parse(args); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return nil
		}
		return e
	}
	args = global.Args()
	if len(args) > 1 && args[0] == "help" {
		args = append(append([]string(nil), args[1:]...), "--help")
	}
	if len(args) == 0 || args[0] == "help" {
		fmt.Fprint(w, usage)
		return nil
	}
	name, args := args[0], args[1:]
	if name == "repos" {
		name = "repo"
		if len(args) == 0 || (strings.HasPrefix(args[0], "-") && !helpArg(args[0])) {
			args = append([]string{"list"}, args...)
		}
	}
	// Reserve resource verbs so a mistyped read command cannot add a peer.
	if name == "peer" && len(args) == 2 && !helpArg(args[0]) {
		if _, verb := resources["peer"].verbs[args[0]]; !verb {
			name = "legacy peer"
		}
	}
	if resource, ok := resources[name]; ok {
		if len(args) == 0 || helpArg(args[0]) {
			fmt.Fprint(w, resource.help)
			return nil
		}
		handler, ok := resource.verbs[args[0]]
		if !ok {
			return fmt.Errorf("unknown %s command %q; run muh-disk %s --help", name, args[0], name)
		}
		name, args = handler, args[1:]
		if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") && name != "repo create" && name != "repo update" {
			fmt.Fprint(w, resource.help)
			return nil
		}
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(w)
	switch name {
	case "setup", "repo create", "repo update":
		opt := disk.Defaults()
		device := fs.String("device", opt.Device, "local device identity")
		history := fs.String("history", opt.History, "initial fetch history: full, none (latest snapshot), or a duration such as 30d")
		mime := fs.String("mime", opt.MIME, "comma-separated MIME rules for external blobs (empty stores all files in Git)")
		stage := fs.Bool("stage", opt.Stage, "keep a source copy for delivery; use --stage=false to rely on the original file")
		gitdir := fs.String("git-dir", "", "separate Git directory for a new worktree")
		fs.Usage = func() {
			if name == "setup" {
				fmt.Fprint(w, setupUsage)
			} else {
				fmt.Fprint(w, repoUsage)
			}
			fs.PrintDefaults()
		}
		if e := fs.Parse(setupArgs(fs, args)); e != nil {
			if errors.Is(e, flag.ErrHelp) {
				return nil
			}
			return e
		}
		if fs.NArg() != 1 {
			return fmt.Errorf("%s requires one worktree DIRECTORY; run muh-disk %s --help", name, name)
		}
		r, e := disk.ConfigureRepo(fs.Arg(0), strings.TrimPrefix(name, "repo "), func(opt *disk.Options) {
			fs.Visit(func(f *flag.Flag) {
				switch f.Name {
				case "device":
					opt.Device = *device
				case "history":
					opt.History = *history
				case "mime":
					opt.MIME = *mime
				case "stage":
					opt.Stage = *stage
				case "git-dir":
					opt.GitDir = *gitdir
				}
			})
		})
		if e == nil {
			if name == "repo update" {
				fmt.Fprintln(w, "Updated", r.Root)
			} else {
				fmt.Fprintln(w, "Enrolled", r.Root)
			}
		}
		return e
	case "peer pair":
		port := fs.Int("port", 0, "SSH port (default: SSH configuration)")
		alias := fs.String("name", "", "local peer name (default: hostname or IP)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return errors.New("usage: muh-disk peer pair [--port PORT] [--name NAME] [user@]HOST")
		}
		return disk.Pair(*dir, global.NFlag() != 0, fs.Arg(0), *port, *alias, w)
	case "whoami":
		fs.Usage = func() {
			fmt.Fprintln(w, "Usage: muh-disk [--repo DIRECTORY] whoami\nShow local IP addresses and the SSH peer command to run on another device.\nOutside a worktree, list all enrolled folders. Use an IP reachable from the other device.")
		}
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("usage: muh-disk [--repo DIRECTORY] whoami")
		}
		return disk.Whoami(w, *dir, global.NFlag() != 0)
	case "repo show", "repo delete":
		fs.Usage = func() { fmt.Fprint(w, repoUsage) }
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: muh-disk %s DIRECTORY", name)
		}
		r, err := disk.ConfigureRepo(fs.Arg(0), strings.TrimPrefix(name, "repo "), nil)
		if err != nil {
			return err
		}
		if name == "repo delete" {
			fmt.Fprintln(w, "Forgot", fs.Arg(0))
			return nil
		}
		info, err := r.Status()
		if err == nil {
			fmt.Fprintln(w, info)
		}
		return err
	case "repo list":
		fs.Usage = func() { fmt.Fprint(w, repoUsage) }
		porcelain := fs.Bool("porcelain", false, "machine-readable list")
		if e := fs.Parse(args); e != nil {
			if errors.Is(e, flag.ErrHelp) {
				return nil
			}
			return e
		}
		if fs.NArg() != 0 {
			return errors.New("usage: muh-disk repo list [--porcelain]")
		}
		repos, e := disk.Repos()
		for _, p := range repos {
			listLine(w, "repo", p, *porcelain)
		}
		return e
	case "pointer":
		if len(args) != 1 {
			return errors.New("usage: muh-disk pointer FILE")
		}
		f, e := os.Open(args[0])
		if e != nil {
			return e
		}
		defer f.Close()
		p, e := blob.Pointer(f)
		if e == nil {
			fmt.Fprint(w, p)
		}
		return e
	case "daemon":
		interval := fs.Duration("interval", 15*time.Second, "time between sweeps")
		if e := fs.Parse(args); e != nil {
			return e
		}
		if fs.NArg() != 0 || *interval <= 0 {
			return errors.New("usage: muh-disk daemon [--interval 15s]")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return disk.Daemon(ctx, w, *interval)
	case "integrate-push":
		if len(args) != 1 {
			return errors.New("invalid push request")
		}
		return disk.IntegratePush(args[0])

	case "receive":
		if len(args) != 1 {
			return errors.New("invalid delivery request")
		}
		return disk.Receive(args[0], os.Stdin, w)
	}
	r, e := disk.Open(*dir)
	if e != nil {
		return e
	}
	switch name {
	case "legacy peer":
		return r.Peer(args[0], args[1])
	case "peer create", "peer update":
		if len(args) != 2 {
			return fmt.Errorf("usage: muh-disk %s NAME TARGET", name)
		}
		return r.ChangePeer(strings.TrimPrefix(name, "peer "), args[0], args[1])
	case "peer delete":
		if len(args) != 1 {
			return errors.New("usage: muh-disk peer delete NAME")
		}
		return r.ChangePeer("delete", args[0], "")
	case "peer show":
		if len(args) != 1 {
			return errors.New("usage: muh-disk peer show NAME")
		}
		target, ok := r.Peers[args[0]]
		if !ok {
			return fmt.Errorf("unknown peer %q", args[0])
		}
		fmt.Fprintf(w, "%s  %q\n", args[0], target)
		return nil
	case "peer list":
		machine := fs.Bool("porcelain", false, "machine-readable list")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("usage: muh-disk peer list [--porcelain]")
		}
		for _, peer := range r.PeerNames() {
			listLine(w, peer, r.Peers[peer], *machine)
		}
		if len(r.Peers) == 0 && !*machine {
			fmt.Fprintln(w, "No configured peers.")
		}
		return nil
	case "job list":
		if len(args) != 0 {
			return errors.New("usage: muh-disk job list")
		}
		jobs, err := r.Jobs()
		if err == nil {
			fmt.Fprint(w, jobs)
		}
		return err
	case "job show":
		if len(args) != 1 {
			return errors.New("usage: muh-disk job show ID")
		}
		job, err := r.Job(args[0])
		if err == nil {
			fmt.Fprintln(w, job)
		}
		return err
	case "changes":
		porcelain := fs.Bool("porcelain", false, "machine-readable list")
		sync := fs.Bool("sync", false, "integrate metadata before comparing")
		if e := fs.Parse(args); e != nil {
			return e
		}
		if fs.NArg() != 0 {
			return errors.New("usage: muh-disk changes [--sync] [--porcelain]")
		}
		items, e := r.Changes(*sync)
		for _, c := range items {
			listLine(w, c.Kind, c.Path, *porcelain)
		}
		return e
	case "commit":
		var del, restore paths
		fs.Var(&del, "delete", "confirm missing path (repeatable)")
		fs.Var(&restore, "restore", "confirm re-addition (repeatable)")
		if e := fs.Parse(args); e != nil {
			return e
		}
		if fs.NArg() != 0 {
			return errors.New("commit accepts --delete PATH or --restore PATH; all other files are scanned automatically")
		}
		info, e := r.Commit(del, restore)
		if info != "" {
			fmt.Fprintln(w, info)
		}
		return e
	case "pause", "resume", "retry", "cancel":
		if len(args) != 1 {
			return fmt.Errorf("usage: muh-disk %s ID", name)
		}
		return r.Control(name, args[0])
	}
	if len(args) > 0 {
		return fmt.Errorf("unexpected arguments to %s", name)
	}
	switch name {
	case "status":
		s, e := r.Status()
		if e == nil {
			fmt.Fprintln(w, s)
		}
		return e
	case "sync":
		s, e := r.Sync()
		if s != "" {
			fmt.Fprintln(w, s)
		}
		return e
	case "transfer":
		if e := r.Transfer(); e != nil {
			return e
		}
		fmt.Fprintln(w, "Delivery queue updated. Run muh-disk worker once or muh-disk worker run.")
		return nil
	case "work":
		return r.Work()
	default:
		return fmt.Errorf("unknown command %q; run muh-disk help", name)
	}
}
