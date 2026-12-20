//go:build linux && !android

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/UberDever/muh-disk/internal/replica"
)

const usage = `muh-disk [options] ENTITY ACTION [arguments]

  repo       List, create, share and sync repositories
  peer       Pair devices and discover shares
  transfer   Inspect and control incoming files
  log        Read or export saved events
  settings   Configure this device and local archiving

  howto      Browse offline guides by number, name or search words
  serve      Listen for peers across all attached repositories
  update     Download the latest verified Linux archive here
  version    Print the installed version (also --version)

  -v            Show full logs instead of recent events
  --repo DIR    Repository folder (default is the current directory)
  --listen IP   Override automatic LAN selection and bind outgoing connections

Run muh-disk help ENTITY for actions. Example: muh-disk repo accept phone personal
`

type action struct {
	group, verb, key, operands, description string
	min, max                                int
}

// Keep usage, argument counts and dispatch keys together.
var actions = []action{
	{"repo", "list", "repos", "", "List attached repositories and their folders", 0, 0},
	{"repo", "deinit", "deinit", "[DIR]", "Unregister this folder locally, keeping files and Git history", 0, 1},
	{"repo", "init", "init", "[--mime RULES]", "Create a repository in the selected folder", 0, 0},
	{"repo", "info", "info", "", "Show local settings and blob MIME rules", 0, 0},
	{"repo", "status", "status", "[DIR]", "Show HEAD, checkpoint and file states", 0, 1},
	{"repo", "stage", "stage", "[PATH ...]", "Stage named files or all changes if omitted", 0, -1},
	{"repo", "unstage", "unstage", "PATH ...", "Undo staging", 1, -1},
	{"repo", "remove", "remove", "PATH ...", "Remove tracked files locally and stage deletion", 1, -1},
	{"repo", "restore", "restore", "PATH ...", "Restore selected files", 1, -1},
	{"repo", "discard", "discard", "PATH ...", "Discard local changes", 1, -1},
	{"repo", "commit", "commit", "", "Commit submitted changes locally", 0, 0},
	{"repo", "peers", "peers", "", "List authorized peers", 0, 0},
	{"repo", "share", "share", "PEER", "Grant access to a paired device", 1, 1},
	{"repo", "unshare", "unshare", "PEER", "Revoke access to this repository", 1, 1},
	{"repo", "accept", "accept", "PEER REPO", "Create a replica here and sync", 2, 2},
	{"repo", "sync", "sync", "[PEER ...]", "Sync with selected or all authorized peers", 0, -1},
	{"repo", "resolve", "resolve", "PEER local|peer", "Resolve conflicts using one side and sync", 2, 2},
	{"repo", "gc", "gc", "", "Collect unused local data", 0, 0},
	{"repo", "archive", "archive", "", "Run the local archive rule", 0, 0},
	{"peer", "list", "devices", "", "List paired devices and fingerprints", 0, 0},
	{"peer", "invite", "invite", "", "Print this device's invitation", 0, 0},
	{"peer", "pair", "pair", "NAME INVITATION", "Save the other device's invitation", 2, 2},
	{"peer", "unpair", "unpair", "PEER", "Revoke access across all repositories", 1, 1},
	{"peer", "offers", "offers", "[PEER]", "List shares from one or all paired devices", 0, 1},
	{"transfer", "list", "transfer-list", "", "Show active and failed downloads with byte counts", 0, 0},
	{"transfer", "watch", "transfer-watch", "", "Refresh live progress once per second", 0, 0},
	{"transfer", "cancel", "transfer-cancel", "PATH ... | --all", "Cancel queued or receiving files", 0, -1},
	{"transfer", "retry", "transfer-retry", "PATH ... | --all", "Retry failed or cancelled files", 0, -1},
	{"log", "show", "log-show", "[--device]", "Show recent repository or device events (-v for full logs)", 0, 0},
	{"log", "export", "log-export", "[--device] FILE", "Save all rotated logs as a ZIP", 1, 1},
	{"settings", "show", "settings-show", "", "Show device name and state directory", 0, 0},
	{"settings", "name", "name", "NAME", "Set this device's name", 1, 1},
	{"settings", "archive", "archive-set", "FOLDER DAYS", "Set the selected repository's archive rule", 2, 2},
	{"", "serve", "serve", "", "Serve all registered repositories", 0, 0},
	{"", "version", "version", "", "Print the installed version", 0, 0},
	{"", "update", "update", "", "Download and verify the latest Linux archive", 0, 0},
}

func (a action) usage() string {
	return "muh-disk " + strings.TrimSpace(a.group+" "+a.verb) + " " + a.operands
}

func help(group, verb string) (string, error) {
	if group == "" {
		return usage, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "muh-disk %s ACTION [options] [arguments]\n\n", group)
	w := tabwriter.NewWriter(&b, 0, 4, 3, ' ', 0)
	found := false
	for _, a := range actions {
		if a.group != group || verb != "" && verb != a.verb {
			continue
		}
		found = true
		fmt.Fprintf(w, "  %s %s\t%s\n", a.verb, a.operands, a.description)
	}
	if !found {
		return "", fmt.Errorf("unknown command %q. Run muh-disk help", strings.TrimSpace(group+" "+verb))
	}
	w.Flush()
	switch group {
	case "peer":
		b.WriteString("\nPair both ways. Invite and serve prefer a private 192.168.x.x LAN address. Use --listen IP to override. A PEER is a name or fingerprint.\n")
	case "repo":
		b.WriteString("\nUse --repo DIR to select a folder. PEER and REPO accept a unique name or full ID.\n")
	case "transfer":
		b.WriteString("\nUse --repo DIR in a second terminal during sync, accept or serve.\nAfter exit, retry --all resumes pending checkout. Paths are relative to the repository.\n")
	case "settings":
		b.WriteString("\nUse --repo DIR for archive settings. See repo info for current values.\n")
	}
	return b.String(), nil
}

type options struct {
	folder, addr, mime, group, cmd, output string
	args                                   []string
	all, verbose, device                   bool
}

func parseCLI(argv []string) (options, error) {
	var opt options
	fail := func(err error) (options, error) { return options{}, err }
	if len(argv) > 0 && (argv[0] == "--version" || argv[0] == "-version") {
		if len(argv) != 1 {
			return fail(errors.New("use --version by itself"))
		}
		argv = []string{"version"}
	}
	fs := flag.NewFlagSet("muh-disk", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opt.folder, "repo", ".", "")
	fs.StringVar(&opt.addr, "listen", "", "")
	fs.StringVar(&opt.mime, "mime", replica.DefaultMIMERules, "")
	fs.BoolVar(&opt.verbose, "v", false, "")
	fs.BoolVar(&opt.device, "device", false, "")
	fs.BoolVar(&opt.all, "all", false, "")
	fs.BoolFunc("version", "", func(string) error { return errors.New("use --version by itself") })
	parse := func() error {
		err := fs.Parse(argv)
		argv = fs.Args()
		return err
	}
	err := parse()
	if errors.Is(err, flag.ErrHelp) || err == nil && len(argv) == 0 {
		opt.output = usage
		return opt, nil
	}
	if err != nil {
		return fail(err)
	}
	first := argv[0]
	argv = argv[1:]
	if first == "howto" || first == "help" && len(argv) == 1 && argv[0] == "howto" {
		if fs.NFlag() != 0 {
			return fail(errors.New("use muh-disk howto without global options"))
		}
		if first == "help" {
			argv = []string{"--help"}
		}
		// Like help, guides work without a device, repository or server lock.
		opt.output, err = howto(argv)
		return opt, err
	}
	if first == "help" {
		if len(argv) > 2 {
			return fail(errors.New("usage: muh-disk help [ENTITY [ACTION]]"))
		}
		argv = append(argv, "", "")
		opt.output, err = help(argv[0], argv[1])
		return opt, err
	}
	var group string
	switch first {
	case "repo", "peer", "transfer", "settings", "log":
		group = first
		if len(argv) == 0 || len(argv) == 1 && (argv[0] == "help" || argv[0] == "-h" || argv[0] == "--help") {
			opt.output, err = help(group, "")
			return opt, err
		}
		first = argv[0]
		argv = argv[1:]
	}
	for _, a := range actions {
		if a.group != group || a.verb != first {
			continue
		}
		if a.key == "version" && (len(argv) != 0 || fs.NFlag() != 0) {
			return fail(errors.New("use muh-disk version or muh-disk --version by itself"))
		}
		if err := parse(); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				opt.output = strings.TrimSpace(a.usage()) + "\n" + a.description + "\n"
				return opt, nil
			}
			return fail(err)
		}
		var flags = make(map[string]bool)
		fs.Visit(func(f *flag.Flag) { flags[f.Name] = true })
		if flags["device"] && (group != "log" || flags["repo"]) {
			return fail(errors.New("--device selects the device log and cannot be combined with --repo"))
		}
		if flags["mime"] && a.key != "init" {
			return fail(errors.New("--mime applies only to repo init"))
		}
		control := a.key == "transfer-retry" || a.key == "transfer-cancel"
		if len(argv) < a.min || a.max >= 0 && len(argv) > a.max || control && opt.all == (len(argv) > 0) || flags["all"] && !control {
			return fail(fmt.Errorf("usage: %s", strings.TrimSpace(a.usage())))
		}
		if a.key == "deinit" {
			if len(argv) == 1 {
				if flags["repo"] {
					return fail(errors.New("choose either --repo DIR or repo deinit DIR"))
				}
				opt.folder, argv = argv[0], nil
			}
			if opt.folder == "" {
				return fail(errors.New("repository folder cannot be empty"))
			}
		}
		if a.key == "resolve" && argv[1] != "local" && argv[1] != "peer" {
			return fail(fmt.Errorf("usage: %s", a.usage()))
		}
		opt.group, opt.cmd, opt.args = group, a.key, argv
		return opt, nil
	}
	if group != "" {
		return fail(fmt.Errorf("unknown %s action %q. Run muh-disk help %s", group, first, group))
	}
	for _, a := range actions {
		if a.key == first {
			return fail(fmt.Errorf("use muh-disk %s %s", a.group, a.verb))
		}
	}
	return fail(fmt.Errorf("unknown command %q. Run muh-disk help", first))
}
