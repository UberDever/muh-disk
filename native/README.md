# muh-disk native prototype

Use two native devices on the same LAN. Each owns a Git worktree. A repo commit captures small files and media pointers. A metadata sync exchanges commits. Choose **Download** on the receiving device when you want the media itself.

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

1. On each device, open the repo. Open **Manage peers → This device** or run `muh-disk whoami`. Copy the address starting with the reachable LAN IP, including the port, `#`, and the entire fingerprint.
2. On Linux, enter `muh-disk peer pair IP` and compare the fingerprint at the prompt with the device in front of you. You can also run `muh-disk peer pair 'HOST:PORT#ID'` with the other device’s address. On the other device, enter the Linux address under **Manage peers → Pair a peer**. This authorizes both identities for this repo.
3. Put a photo in the source repo. Use **Review and commit → Commit reviewed changes**, or run `muh-disk repo review` followed by `muh-disk repo commit`. Keep the source daemon or serving Android app available.
4. On the receiver, run `muh-disk repo sync` and `muh-disk blob list`, or choose **Sync metadata → Files and transfers**. Tap **Download** beside the photo, or run `muh-disk blob pull 'photos/example.jpg'` with its exact listed path.
5. The receiver writes a receipt after verifying the file. Choose **Publish receipts and metadata**, or publish receipts with `muh-disk repo push` and integrate them with `muh-disk repo fetch` on the source.

## Working offline

`repo commit` stages your reviewed changes. If a peer is unavailable, you can leave the pending work to the daemon. Repeated commit requests use the latest staged changes. Each repo runs its pending metadata work in fetch, commit, push order.

Use `job list`, `job pause RELPATH`, `job resume RELPATH`, `job cancel RELPATH` and `job retry RELPATH` for manually requested transfers. Received IPFS blocks survive restarts. A retry that finds a complete matching destination file can write its receipt immediately. If a different file already occupies the path, move it aside and retry.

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

The prototype fetches full Git history. Media that matches the configured rules is staged as content-addressed blocks in the repo’s Git directory. These blocks persist across restarts, including after a cancelled transfer. This version retains them until you remove the repository storage yourself. Account for the blockstore when choosing free space. Peers connect directly over the LAN using the configured port and mutual TLS. This version exchanges verified IPFS UnixFS blocks over that connection.
