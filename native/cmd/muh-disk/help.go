package main

import (
	"fmt"
	"strings"

	"github.com/UberDever/muh-disk/native/version"
)

// Leaf commands and command groups share this table so "help", "--help",
// terminal usage errors and the actual parser agree on the accepted syntax.
type usage struct {
	name        string
	args        string
	description string
}

var commands = []usage{
	{"version", "", "Print the installed muh-disk version. Alias: --version."},
	{"repo create", "[PATH] [--device NAME] [--port PORT] [--original-ttl full|Nd|none]", "Create a repo in PATH (default: current directory). Each new repo gets its own port automatically. Run whoami in that repo for its pairing address. Use --port to choose a port, --device to set the label, and --original-ttl to change full retention. Re-enrolled repos keep their settings."},
	{"repo list", "", "List the paths registered by this Linux user."},
	{"repo status", "", "Show the shared metadata format version, pending metadata work, original-file expiry and retained-stage release reasons."},
	{"repo review", "", "Preview additions, missing paths and reappearing files before committing."},
	{"repo commit", "[--delete RELPATH | --restore RELPATH]...", "Stage local changes, fetch peer metadata, commit and publish. Offline work stays queued. Use --delete for each intentionally removed path, or --restore to add a previously deleted file back. Repeated requests replace pending commit work."},
	{"repo sync", "", "Fetch and publish committed metadata, including delivery receipts. The result shows whether your local commit changed and how many peers received an update. Use repo commit to record new local edits. Use repo blob pull to receive file contents stored as blobs."},
	{"repo open", "[PATH]", "Register an existing native worktree in the local repository list. Use -C PATH or cd PATH to target it in future commands."},
	{"repo update", "NAME | --port auto|PORT", "Set this repo’s local device label, or change its listening port while its daemon is stopped. Use --port auto to assign a free port. After changing the port, restart the daemon and use whoami to give the updated invitation to this repo’s peers."},
	{"repo delete", "[PATH] [--force]", "Detach the selected repo and stop its daemon. Files and Git history stay on disk. For a missing or inaccessible folder, run muh-disk repo delete --force PATH using the exact path from repo list. This forgets the registration without opening the folder. PATH defaults to -C DIR or the current directory."},
	{"repo rules", "[--mime CSV] [--min-bytes N] [--original-ttl full|Nd|none]", "Set the original-file retention period. Full (alias off, the default) keeps originals and lets a receiver issue delivery receipts. Use 7d for seven days or none for immediate expiry after durable staging. A TTL-enabled receiver can download a file. Only a receiver with retention set to full/off issues an ACK. Use mime --help for content routing."},
	{"repo fetch", "", "Fetch and integrate metadata from paired peers. File downloads are started separately with repo blob pull."},
	{"repo push", "", "Publish committed metadata, including delivery receipts, to paired peers. Offline work can be retried by the daemon."},
	{"repo reset", "ID", "Set the clean worktree, Git index and local branch to this peer’s already-fetched tip. The previous tip is saved under refs/muh-disk/recovery/. See repo peer list for IDs."},
	{"repo rebase", "ID", "Replay your local linear commits onto this peer’s already-fetched tip. Start with a clean index and worktree. A conflicting replay leaves the original checkout in place."},
	{"repo resolve", "ID local|peer", "Resolve the indicated integration conflict by choosing the local or peer version. See repo status for conflicts."},
	{"whoami", "", "Show this repo's device identity and LAN pairing addresses. Give one reachable address to a peer."},
	{"repo peer pair", "IP[:PORT] | HOST:PORT#ID", "Enter an IP (default port 4771) or HOST:PORT and compare fingerprints. For a device with multiple repos, copy the full invitation from whoami in the matching repo. Pair both directions and keep the peer's daemon or Android app available."},
	{"repo peer list", "", "List this repo's trusted peers."},
	{"repo peer remove", "ID", "Remove trust in a paired peer by its device ID."},
	{"mime list", "", "List this repo’s file types routed to blob storage. New repos select images, video, audio and application/octet-stream. The size threshold also applies."},
	{"mime defaults", "", "Restore the built-in blob MIME rules for this repo. Your size threshold and retention setting stay in place. Review and commit on the device holding the files to apply the new rules."},
	{"mime create", "RULE", "Add a MIME type or wildcard, for example 'image/jpeg' or 'image/*'. Quote wildcard rules in your shell."},
	{"mime update", "OLD NEW", "Replace a MIME rule, for example muh-disk mime update 'audio/*' 'audio/ogg'."},
	{"mime delete", "RULE", "Remove a MIME rule from this repo. Files can still qualify through other rules or the size threshold."},
	{"repo blob list", "", "List media paths and content identifiers in this repository's metadata."},
	{"repo blob pull", "[PATH-OR-PATTERN ...]", "With no arguments, receive every committed blob, including nested files. Pass exact paths or quote patterns. '*.jpg' matches filenames at any depth. 'photos/*.jpg' matches files directly under photos/. Use -- before a filename such as --help. Use repo job list for results and repo sync to share receipts from a full-retention receiver."},
	{"repo job list", "", "Show saved transfer jobs and their state."},
	{"repo job pause", "RELPATH", "Pause the saved transfer for this repository-relative path."},
	{"repo job resume", "RELPATH", "Continue a saved transfer and reuse verified blocks. Alias: repo job retry."},
	{"repo job cancel", "RELPATH", "Cancel the saved transfer and retain received blocks."},
	{"repo job retry", "RELPATH", "Alias for repo job resume. Continue a saved transfer and reuse verified blocks."},
	{"daemon run", "[--all]", "Serve the selected repo and retry pending work. With --all, serve every repo in repo list and pick up new enrollments while running. Run in a terminal or foreground service. Use Ctrl-C to stop the process."},
	{"daemon install", "[--user NAME] [--config-home DIR]", "Install and start a Debian/Devuan SysVinit boot service for all your registered repos. Run as the repo owner and approve the sudo prompt. Run again after upgrading muh-disk. An administrator can set the repo owner with --user and a custom XDG_CONFIG_HOME with --config-home."},
	{"daemon status", "[--boot [--user NAME]]", "Show whether the daemon for this repo is running. Use --boot to check the SysVinit service for your account from any directory."},
	{"daemon uninstall", "[--user NAME]", "Stop and remove your SysVinit boot service. Run as the repo owner and approve the sudo prompt, or specify --user as an administrator. Your registered repos stay available."},
	{"daemon stop", "", "Stop this repo's local daemon. Saved work can resume the next time it runs."},
	{"schedule show", "", "Show the daily schedule, latest run and pending work for this repo."},
	{"schedule set", "HH:MM", "Choose a daily local time (for example 02:30). When a paired LAN peer is reachable, the daemon integrates metadata, records eligible local changes, publishes and receives missing blobs. Use schedule show for results or items that need review. Use daemon install to run at boot."},
	{"schedule off", "", "Turn off this repo’s daily schedule."},
}

const repoOverview = `muh-disk repo

  repo create [PATH]  Create or enroll a worktree
  repo list           List enrolled worktrees
  repo delete [PATH]  Detach a repo; use --force to forget a missing folder
  repo status         Show pending work and conflicts
  repo review         Preview local changes
  repo commit         Fetch, commit local edits and publish
  repo sync           Exchange committed metadata and receipts
  repo peer           Pair and manage devices
  repo blob           List and receive files
  repo job            Inspect and control transfers

Select a repo from anywhere: muh-disk -C ~/work repo status
Run muh-disk repo blob pull to download files, or muh-disk repo --help for all repo commands.
`

func lookup(name string) (usage, bool) {
	for _, cmd := range commands {
		if cmd.name == name {
			return cmd, true
		}
	}
	return usage{}, false
}

func help(topic []string) (string, error) {
	name := strings.Join(canonicalArgs(topic), " ")
	if name == "" {
		return "muh-disk " + version.Name + "\n\n" + `muh-disk [-C DIR] COMMAND

  repo     Create, inspect, commit and sync a worktree
  mime     Manage file types routed to blob storage
  daemon   Serve repos and install a Linux boot service
  schedule Set a daily local time for this repo's background work
  version  Show the installed application version (--version)
  whoami   Show this device's LAN pairing addresses

Start on Linux
  muh-disk repo create ~/disk
  muh-disk -C ~/disk whoami
  muh-disk -C ~/disk daemon run

Pair both devices with repo peer pair. Run repo commit on the source, then repo sync
and repo blob pull on the receiver. Use repo blob pull '*.jpg' to download just JPEGs.

Run muh-disk COMMAND --help for commands, options and examples.
-C DIR selects the worktree root and defaults to the current directory.
`, nil
	}
	if cmd, ok := lookup(name); ok {
		return fmt.Sprintf("Usage: muh-disk [-C DIR] %s\n\n%s\n", strings.TrimSpace(name+" "+cmd.args), cmd.description), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Usage: muh-disk [-C DIR] %s COMMAND\n\n", name)
	found := false
	for _, cmd := range commands {
		if strings.HasPrefix(cmd.name, name+" ") {
			switch cmd.name {
			case "repo create":
				fmt.Fprintln(&b, "Everyday commands")
			case "repo open":
				fmt.Fprintln(&b, "\nRepository management")
			case "repo fetch":
				fmt.Fprintln(&b, "\nOne-way metadata exchange")
			case "repo peer pair":
				fmt.Fprintln(&b, "\nTrusted peers")
			case "repo blob list":
				fmt.Fprintln(&b, "\nBlobs and transfer jobs")
			case "repo reset":
				fmt.Fprintln(&b, "\nHistory and conflicts")
			case "repo job retry":
				continue
			}
			line := strings.TrimSpace(cmd.name + " " + cmd.args)
			if cmd.name == "repo job resume" {
				line += "   (alias: repo job retry)"
			}
			fmt.Fprintln(&b, "  "+line)
			found = true
		}
	}
	if found {
		fmt.Fprintln(&b, "\nAdd --help to a command for details.")
		return b.String(), nil
	}
	return "", fmt.Errorf("unknown command %q; run muh-disk --help", name)
}
