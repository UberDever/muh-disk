package main

import (
	"fmt"
	"strings"
)

// Leaf commands and command groups share this table so "help", "--help",
// terminal usage errors and the actual parser agree on the accepted syntax.
type usage struct {
	name        string
	args        string
	description string
}

var commands = []usage{
	{"repo create", "[PATH] [--device NAME] [--port PORT] [--original-ttl full|Nd|none]", "Create or enroll the selected worktree. PATH defaults to the current directory. The default label is the hostname. New repos listen on port 4771 and use full original-file retention. Use --original-ttl 7d or none to enable expiry. Re-enrolled repos keep their settings."},
	{"repo open", "[PATH]", "Register an existing native worktree in the local repository list. Use -C PATH or cd PATH to target it in future commands."},
	{"repo list", "", "List the paths registered by this Linux user."},
	{"repo status", "", "Inspect this repository, pending metadata work, original-file expiry and retained-stage release reasons."},
	{"repo update", "NAME", "Change this device's label for the selected repository."},
	{"repo delete", "", "Detach this worktree from muh-disk and stop its running daemon. Your files and Git history stay on disk."},
	{"repo review", "", "Review additions, missing paths and reappearing files before committing."},
	{"repo rules", "[--mime CSV] [--min-bytes N] [--original-ttl full|Nd|none]", "Set the original-file retention period. Full (alias off, the default) keeps originals and lets a receiver issue delivery receipts. Use 7d for seven days or none for immediate expiry after durable staging. A TTL-enabled receiver can download a file. Only a receiver with retention set to full/off issues an ACK. Use mime --help for content routing."},
	{"repo commit", "[--delete RELPATH | --restore RELPATH]...", "Stage local changes for a metadata commit. Use --delete for each intentionally removed path, or --restore to add a previously deleted file back. Repeated requests replace pending commit work. A queued commit can finish after the next successful fetch."},
	{"repo fetch", "", "Fetch and integrate metadata from paired peers. File downloads are started separately with blob pull."},
	{"repo push", "", "Publish committed metadata, including delivery receipts, to paired peers. Offline work can be retried by the daemon."},
	{"repo sync", "", "Fetch, integrate and publish metadata for this worktree."},
	{"repo reset", "ID", "Set the clean worktree, Git index and local branch to this peer’s already-fetched tip. The previous tip is saved under refs/muh-disk/recovery/. See peer list for IDs."},
	{"repo rebase", "ID", "Replay your local linear commits onto this peer’s already-fetched tip. Start with a clean index and worktree. A conflicting replay leaves the original checkout in place."},
	{"repo resolve", "ID local|peer", "Resolve the indicated integration conflict by choosing the local or peer version. See repo status for conflicts."},
	{"whoami", "", "Show this repo's device identity and LAN pairing addresses. Give one reachable address to a peer."},
	{"peer pair", "IP | HOST:PORT#ID", "Enter an IP and compare the fingerprint shown on both devices, or paste a full address from the other device’s whoami. Pair both devices and keep the peer's daemon or Android app available."},
	{"peer list", "", "List this repo's trusted peers."},
	{"peer remove", "ID", "Remove trust in a paired peer by its device ID."},
	{"mime list", "", "List this repo’s file types routed to blob storage. New repos select images, video, audio and application/octet-stream. The size threshold also applies."},
	{"mime defaults", "", "Restore the built-in blob MIME rules for this repo. Your size threshold and retention setting stay in place. Review and commit on the device holding the files to apply the new rules."},
	{"mime create", "RULE", "Add a MIME type or wildcard, for example 'image/jpeg' or 'image/*'. Quote wildcard rules in your shell."},
	{"mime update", "OLD NEW", "Replace a MIME rule, for example muh-disk mime update 'audio/*' 'audio/ogg'."},
	{"mime delete", "RULE", "Remove a MIME rule from this repo. Files can still qualify through other rules or the size threshold."},
	{"blob list", "", "List media paths and content identifiers in this repository's metadata."},
	{"blob pull", "RELPATH", "Download a file from blob list into the selected worktree. A receiver set to full/off records a receipt after verification, including when a matching file already exists. Run repo push to share receipts."},
	{"job list", "", "Show saved transfer jobs and their state."},
	{"job pause", "RELPATH", "Pause the saved transfer for this repository-relative path."},
	{"job resume", "RELPATH", "Continue this saved transfer."},
	{"job cancel", "RELPATH", "Cancel the saved transfer and retain received blocks."},
	{"job retry", "RELPATH", "Retry this transfer. Verified blocks can be reused."},
	{"daemon run", "", "Serve this repo on its configured TCP port and retry pending work. Runs in the foreground for a service manager. Use Ctrl-C or daemon stop to shut down."},
	{"daemon status", "", "Show whether the local daemon for this repo is running."},
	{"daemon stop", "", "Stop this repo's local daemon. Saved work can resume the next time it runs."},
}

func lookup(name string) (usage, bool) {
	for _, cmd := range commands {
		if cmd.name == name {
			return cmd, true
		}
	}
	return usage{}, false
}

func help(topic []string) (string, error) {
	name := strings.Join(topic, " ")
	if name == "" {
		return `muh-disk [-C DIR] COMMAND

  repo     Create, inspect, commit and sync a worktree
  peer     Pair and manage devices for this repo
  mime     Manage file types routed to blob storage
  blob     List or download media
  job      Inspect and control transfers
  daemon   Serve this repo and retry pending transfers
  whoami   Show this device's LAN pairing addresses

Start on Linux:
  muh-disk repo create ~/disk
  muh-disk -C ~/disk whoami
  muh-disk -C ~/disk daemon run

Pair both devices with peer pair, commit and sync metadata with repo commit
and repo sync, then download media with blob pull RELPATH.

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
			fmt.Fprintf(&b, "  %s\n", strings.TrimSpace(cmd.name+" "+cmd.args))
			found = true
		}
	}
	if found {
		fmt.Fprintln(&b, "\nAdd --help to a command for details.")
		return b.String(), nil
	}
	return "", fmt.Errorf("unknown command %q; run muh-disk --help", name)
}
