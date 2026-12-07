# muh-disk native prototype

Use two native devices on the same LAN. Each owns a Git worktree. A repo commit records the files you review. By default, small text files go straight into Git. Media and files at least 8 MiB get a pointer in Git and can be downloaded separately. A metadata sync exchanges commits. Choose **Download** on the receiving device when you want the media itself.

Start with a fresh worktree on each device. To try files from the Termux prototype, copy the user files into the new worktree and commit them there.

## Linux

Download `muh-disk-linux-amd64.tar.gz` for x86-64 Linux. Install the executable for your user:

```sh
mkdir -p "$HOME/.local/bin"
tar -xzf muh-disk-linux-amd64.tar.gz -C "$HOME/.local/bin" muh-disk
export PATH="$HOME/.local/bin:$PATH"
```

For future login shells, add the export line to `~/.profile` if needed. The executable includes libgit2 and the transfer client. Run this on each Linux device, choosing a worktree on that device:

```sh
muh-disk repo create "$HOME/disk" --device "$(hostname)"
cd "$HOME/disk"
muh-disk whoami
muh-disk daemon run
```

Leave this terminal running or use `muh-disk -C /absolute/path/to/disk daemon run` as a foreground process under your service manager. Use another terminal in the repo to issue commands. Use `--port 4772` at creation for a second worktree served on the same device. The default TCP port is 4771.

## Android

Install the native arm64 APK. Tap **Set up storage access**. On GrapheneOS grant Storage Scopes for your chosen folder. Create or open a repo in shared storage. Choose the root folder you want to contain both the files and their Git state.

## Pair and transfer

1. On each device, open the repo. Open **Manage peers → This device** and tap **Copy invitation** beside the reachable LAN address, or run `muh-disk whoami` on Linux. The full invitation includes the IP, port, `#` and device fingerprint.
2. On Linux, enter `muh-disk peer pair IP` and compare the fingerprint at the prompt with the device in front of you. You can also run `muh-disk peer pair 'HOST:PORT#ID'` with the other device’s address. On Android open **Manage peers → Add a peer**, enter the Linux IP, tap **Find peer**, compare the ID, then tap **Trust this peer**. If you paste a full invitation, tap **Trust this pairing address**. Pair both directions for this repo.
3. Put a photo in the source repo. Use **Review and commit → Commit reviewed changes**, or run `muh-disk repo review` followed by `muh-disk repo commit`. Keep the source daemon or serving Android app available.
4. On the receiver, run `muh-disk repo sync` and `muh-disk blob list`, or choose **Sync metadata → Files and transfers**. Tap **Download** beside the photo, or run `muh-disk blob pull 'photos/example.jpg'` with its exact listed path.
5. A receiver set to full retention (TTL off) writes a receipt after verifying the file. A receiver with expiry enabled finishes the download without issuing a receipt. Choose **Publish metadata and recorded receipts**, or publish receipts with `muh-disk repo push` and integrate them with `muh-disk repo fetch` on the source.

Several addresses carrying the same fingerprint are different ways to reach the same device on this repo. Choose one reachable address for that device. **Peers trusted by this repository** lists the distinct devices you have added.

Pair each device that should exchange files directly. For a phone, laptop and tablet, add and verify the other two addresses on each device. `muh-disk peer list` shows the directly trusted peers for the current repo.

## Working offline

`repo commit` stages your reviewed changes. If a peer is unavailable, you can leave the pending work to the daemon. Repeated commit requests use the latest staged changes. Each repo runs its pending metadata work in fetch, commit, push order.

Use `job list`, `job pause RELPATH`, `job resume RELPATH`, `job cancel RELPATH` and `job retry RELPATH` for manually requested transfers. Received IPFS blocks survive restarts. A retry verifies an already matching destination file. It records an ACK only when that receiver uses full retention (TTL off). If a different file already occupies the path, move it aside and retry.

## File routing

New repos route `image/*`, `video/*`, `audio/*`, and `application/octet-stream` to blob storage. A file at or above the size threshold also goes to blob storage. The initial threshold is **8 MiB**. Set it with `muh-disk repo rules --min-bytes N`, or use `0` to select by MIME alone.

Existing repos keep their saved settings when you upgrade. If `mime list` shows `*/*`, switch to the media defaults on the **source device** holding the files. On Android choose **Manage blob MIME types → Replace rules with media defaults**, then **Review and commit**. On Linux run these commands.

```sh
muh-disk mime defaults
muh-disk repo review
muh-disk repo commit
```

This changes only MIME routing. The next commit reclassifies files present on that device, keeping the existing size threshold and retention policy. Run `repo sync` on your other devices to integrate that commit. To change how those devices classify their own future commits, set their local MIME rules too.

To customize the list, use `mime list`, `mime create 'application/pdf'`, `mime update 'audio/*' 'audio/ogg'`, and `mime delete 'application/pdf'`. Quote patterns so your shell passes them to muh-disk literally. On Android, open **Manage blob MIME types** inside the repo.

## Original files and delivery receipts

Set the original-file retention for each repo. A fresh repo uses **full** (also called **off**). On Android, choose **Full**, **Duration**, or **None** under **Local copy retention** when creating the repo or in **Repository settings → Save rules**. On Linux, set the policy at creation with `muh-disk repo create ~/disk --original-ttl 7d`, or change it later using one of these settings.

| CLI setting | Worktree originals | After a verified download |
| --- | --- | --- |
| `muh-disk repo rules --original-ttl full` | Keep indefinitely | Issue a delivery receipt |
| `muh-disk repo rules --original-ttl 7d` | Eligible for removal seven days after durable staging | Complete the download without a receipt |
| `muh-disk repo rules --original-ttl none` | Eligible for removal immediately after durable staging | Complete the download without a receipt |

Expiry applies to unchanged local source files and temporary downloads, including while every peer is offline. The metadata pointer stays in Git. Run `repo status` for the removal reason. A source retains its staged bytes until it integrates another device’s matching receipt for that path, CID and size. That receipt can reach the source through any trusted peer carrying the Git history.

For example, set the phone and laptop to **7d** and the storage machine to **full**. A transfer between the phone and laptop leaves each source’s stage available, including when the receiver already has matching bytes. The storage machine issues a receipt when you download there. Publish it with `repo push` and integrate it on the sources with `repo fetch` or `repo sync`. Their workers can then release their stages.

A receipt already issued under full retention remains a promise to retain those exact bytes even if you later enable expiry.

The Linux daemon checks for due work on its five-second tick. Android checks while the repo is active and catches up when you reopen it.

## Manage a worktree

```sh
muh-disk repo list
muh-disk -C "$HOME/disk" repo status
muh-disk -C "$HOME/disk" repo rules
muh-disk -C "$HOME/disk" repo commit --delete 'photos/removed.jpg'
muh-disk -C "$HOME/disk" repo update laptop
muh-disk -C "$HOME/disk" peer list
muh-disk -C "$HOME/disk" daemon status
muh-disk -C "$HOME/disk" daemon stop
```

`repo delete` detaches the selected worktree and leaves its files and Git history on disk. Use `repo create` at the same path to re-enroll it. `repo open PATH` adds an existing, enrolled worktree to this user's list. The local path list is under `${XDG_CONFIG_HOME:-$HOME/.config}/muh-disk/native/repos/`. Repo identity, blocks, jobs and Git history live with the worktree.

Use `muh-disk --help` for the resources and `muh-disk RESOURCE COMMAND --help` for syntax and behavior.

## Diverged histories

`repo fetch` fast-forwards or merges automatically. If it reports a conflict, `repo status` shows the peer ID. Choose one side of the conflicting changes with `muh-disk repo resolve ID local` or `muh-disk repo resolve ID peer`.

You can also act on a peer tip that has already been fetched:

- `muh-disk repo reset ID` replaces local tracked files, the index and the current branch tip with the peer’s revision.
- `muh-disk repo rebase ID` replays local linear commits on top of the fetched peer tip. If replay conflicts, your original checkout stays in place. Local merge commits in the range require using merge integration instead.

Reset and rebase require a clean committed worktree and index. Commit any manual conflict edits first. The old branch tip is retained under `refs/muh-disk/recovery/<old-tip>`. A Git installation can inspect it with `git for-each-ref refs/muh-disk/recovery` and name it with `git branch recovered refs/muh-disk/recovery/<old-tip>`.

## Prototype storage and network

The prototype fetches full Git history. Outgoing media stages are stored by CID under `.git/muh-disk-native/staging/`. An upgrade starts the TTL clock for eligible older native stages when it migrates them. Stages survive restarts, and partially received blocks can be reused after interruption. Account for both the worktree bytes and the blockstore when choosing free space. Peers connect directly over the LAN using the configured port and mutual TLS. This version exchanges verified IPFS UnixFS blocks over that connection.
