# Linux and Android guide

Use two devices on the same LAN. Each owns a Git worktree. A repo commit records and shares local changes. By default, small text files go straight into Git. Media and files at least 8 MiB get a pointer in Git and can be downloaded separately. A metadata sync exchanges commits. Choose **Receive files → Receive pending** on the receiving device to queue missing files, or set a daily automatic update for that repo.

Start with a fresh worktree on each device. [Download the Linux CLI or Android APK](../README.md#install).

## Linux

Download `muh-disk-linux-amd64.tar.gz` for x86-64 Linux. Install the executable for your user:

```sh
mkdir -p "$HOME/.local/bin"
tar -xzf muh-disk-linux-amd64.tar.gz -C "$HOME/.local/bin" muh-disk
export PATH="$HOME/.local/bin:$PATH"
```

For future login shells, add the export line to `~/.profile` if needed. The executable includes libgit2 and the transfer client. Run this on each Linux device, choosing a worktree on that device:

```sh
muh-disk --version
muh-disk repo create "$HOME/disk" --device "$(hostname)"
cd "$HOME/disk"
muh-disk whoami --details
muh-disk daemon install
```

On Debian/Devuan with SysVinit, run `daemon install` once as the user who owns the repos. It requests administrator access, starts the service now, and registers it to run as that user after a reboot. Check it from anywhere with `muh-disk daemon status --boot`. Run the install command again after upgrading the CLI. Use `muh-disk daemon uninstall` to remove the boot service. For a terminal-only session, run `muh-disk daemon run --all` instead.

When upgrading an older manually started `daemon run --all`, stop it in its terminal first. For an older per-repo daemon, run `muh-disk -C PATH daemon stop` so the installed service can take over.

### Multiple repos on one machine

Create each repo in its own directory. List them from anywhere and use `-C` to select one.

```sh
muh-disk repo create ~/work
muh-disk repo list
muh-disk -C ~/work repo status
```

To serve every enrolled repo and retry pending work, run one foreground process in its own terminal or service. It picks up repos you create while it runs. Ctrl-C stops it.

```sh
muh-disk daemon run --all
```

To serve just one repo, run `muh-disk -C ~/work daemon run`. For separate processes, use that command in one terminal and `muh-disk -C ~/disk daemon run` in another. An existing per-repo daemon stays in charge until it exits, then `--all` picks up its repo. Stopping a repo served by `--all` with `daemon stop` pauses that repo until you restart `--all` or re-enroll the repo.

New repos get a port automatically. Use `muh-disk -C ~/work whoami --details` to get that repo’s full pairing invitation, including its port. Pair each repo separately.

If two older repos use the same port, stop the daemons serving one of them (including `--all` if it would pick up that repo). Run `muh-disk -C ~/work repo update --port auto` to assign a free port. Restart that daemon, then use its updated `whoami --details` invitation to pair it again on the other devices. The repo keeps its identity.

## Android

Install the native arm64 APK. Tap **Set up storage access**. On GrapheneOS grant Storage Scopes for your chosen folder. Choose **Create repository** or **Open existing folder** in shared storage. Each repo keeps its files and Git state in that folder. Leave **Listen port** on **Auto** unless you need a specific port.

Open the app with an enrolled repo to start its LAN peer service. Open **☰ → Daemon settings** to see **Daemon running** or **Daemon stopped**, with a **Stop daemon** or **Start daemon** button. The app offers notification permission when you open it with an enrolled repo. Under **Daemon settings**, tap **Enable daemon notifications** or **Daemon notification settings** to check the Android channel. If the notification is in the shade but its icon is hidden, check Android’s setting for hiding silent notification icons. Allow notifications to see the ongoing **muh-disk** notification. You can leave the app while the service listens and transfers. An explicit stop stays in effect until you start the service again. Android can delay scheduled work during deep sleep. After an Android force-stop, open the app again.

The dashboard lists your repos. Tap a row to enter its repo, or the gear to open its settings. Each repo has **Manage peers**, **Whoami · this device**, **Receive files**, **Staging**, and **Repository jobs**. Open **Repository settings** for MIME rules, original-file retention, the size threshold, device name, listen port, or daily schedule. The drawer contains the dashboard and device-wide daemon settings.

**Recent events** stays at the bottom and scrolls independently. The dashboard shows events across repos with their paths. Inside a repo you see its own events. The compact log holds the latest 200 entries in memory while the app process runs. Blue marks information, green completion, amber waiting, and red errors. Each entry has a local timestamp. Scroll to the bottom to follow new events. Tap **Full log** for up to 2,000 recent events, including individual file paths during commit. Android Back or **Collapse** returns to the compact log.

System Back closes the drawer or goes up one screen. On the dashboard press Back twice within two seconds to background the app. A running daemon continues serving repos.

## Daily automatic update

Set a time separately on each repo and device that should run the full cycle. On Linux, run these commands inside the repo.

```sh
muh-disk repo update --schedule 21:30
muh-disk repo update schedule show
muh-disk repo update --schedule off   # when you want to disable it
```

On Android, open the repo’s **Repository settings → Daily schedule**, enter **Local time (24 hour)** and tap **Save schedule**. Use **Turn off schedule** to disable it. Both platforms use the device’s local 24-hour clock. The next occurrence is shown in `repo update schedule show`. A missed run catches up when the daemon can reach a paired peer on the LAN.

Each run fetches from reachable paired peers, commits newly added local files, publishes metadata, and downloads missing blobs. Local edits, removals, restored names awaiting approval, staged changes and disputed files stay available for manual review. Unrelated new files continue syncing. When two devices use the same scheduled time, each also receives a late publication from the other’s run. A matching local TTL removal stays removed. Paused and cancelled downloads stay under your control. Full-retention receivers record delivery receipts for the next metadata exchange.

Use **Status and commit** or `muh-disk repo status` for changes the schedule left for you. Use **Sync metadata with peers** or `muh-disk repo sync` any time for a manual exchange.

## Pair and transfer

1. On each device, open the repo. Open **Manage peers → This device → Show pairing details** and tap **Copy invitation** beside the reachable LAN address, or run `muh-disk whoami --details` on Linux. The full invitation includes the IP, port, `#` and device fingerprint.
2. On Linux, enter `muh-disk repo peer pair IP` and compare the fingerprint at the prompt with the device in front of you. You can also run `muh-disk repo peer pair 'HOST:PORT#ID'` with the other device’s address. On Android open **Manage peers → Add a peer**, enter the Linux IP, tap **Find peer**, compare the ID, then tap **Trust this peer**. If you paste a full invitation, tap **Trust this pairing address**. Pair both directions for this repo.
3. Put a photo in the source repo. Run `muh-disk repo commit` or tap **Status and commit → Commit reviewed changes**. This fetches, commits your edits and publishes. Keep the source daemon or serving Android app available.
4. On the receiver, run `muh-disk repo sync` or tap **Sync metadata with peers** to exchange committed changes. Then run `muh-disk repo blob pull` or tap **Receive files → Receive pending** to download the files.
5. The next **Sync metadata with peers** shares receipts from a full-retention receiver. A receiver with expiry enabled downloads without issuing a receipt.

To unpair a device on Linux, run `muh-disk repo peer remove NAME`. Use `muh-disk repo peer list --details` for the address and fingerprint when names coincide. You can also pass the device ID alone.

On both platforms, sync shows the old and new commit IDs when local history changes. A push reports how many peers received it. If local history stayed the same and there was nothing to publish, you see `No metadata changes`. If a peer is unreachable, the daemon waits at least 15 seconds before the second attempt and 30 seconds before the third. The retry budget survives a restart. After the third failure, the exchange stops. Run `muh-disk repo sync` or tap **Sync metadata with peers** when the peer is back.

If the phone publishes successfully but the PC reports `no route to host`, the phone reached the PC. A PC-initiated fetch uses the address saved on the PC. On the phone, open **Manage peers → This device → Show pairing details** and compare its LAN address with `muh-disk repo peer list --details` on the PC. If the address changed, copy the new invitation and run `muh-disk repo peer pair 'HOST:PORT#ID'` on the PC. Pairing the same device ID updates its address. Matching commit IDs mean both repos already have that metadata revision.

On Android, open **Receive files** and tap a pending file to queue it. To select a pattern, expand **Receive by filename pattern**, enter the pattern and tap **Receive matching files**. The repo’s **Repository jobs** screen shows bytes received for each active file. You can switch apps during a transfer. If Android stops the process, reopen muh-disk to resume saved jobs.

On Linux, pass paths or quoted patterns.

```sh
muh-disk repo blob pull '*.jpg'                 # JPEG filenames at any depth
muh-disk repo blob pull 'photos/*.jpg'          # JPEGs directly under photos/
muh-disk repo blob pull 'clips/*.mp4' cover.png # Combine patterns and exact paths
```

`muh-disk repo blob list` shows committed blob paths missing from this device. An old receipt does not hide a missing file. Use `repo blob list --tag all` for the whole catalog. Android opens **Receive files** on the pending list; tap **Show all files** for the whole catalog.

Run `muh-disk repo blob pull` to receive missing blobs. Bulk pulls skip occupied paths and report how many files they created locally. A repeat can report `Created 0 locally. Skipped 87 existing.` Quote wildcards to select registry paths rather than letting the shell expand them. A single exact path explicitly verifies an existing copy and applies this repo’s receipt policy.

Exact paths are relative to the worktree root.

Several addresses carrying the same fingerprint are different ways to reach the same device on this repo. Choose one reachable address for that device. **Peers trusted by this repository** lists the distinct devices you have added.

Pair each device that should exchange files directly. For a phone, laptop and tablet, add and verify the other two addresses on each device. `muh-disk repo peer list` and Android **Manage peers** ask reachable devices for their self-chosen names. Both cache those names for offline use. Older peers that have never advertised a name appear as **Unknown peer** with a short fingerprint. In Android **Manage peers → Show details**, or with `repo peer list --details`, you can inspect the address and full fingerprint. Set your own name with `muh-disk repo update --device NAME`.

## Working offline

On Android, **Commit reviewed changes** starts a repo worker and returns to the repo immediately. You can navigate or background the app. **Full log** shows staging counts, then fetch, local commit and publish. New blobs still need time to read and stage on the device. The app saves the request before staging. After a restart, the daemon resumes saved work.

`repo commit` stages local changes immediately. Each repo runs its pending metadata work in fetch, commit, push order. If all three fetch attempts fail, the daemon commits the reviewed files locally. A failed push preserves the existing commit. Sync later to publish it.

With the daemon running, a paired peer’s publication is integrated on a background pass. Linux checks about every five seconds when idle. Android wakes its running daemon on arrival and integrates deposited metadata independently of the blob transfer queue. Deleting a blob removes its catalog entry. A downloaded media copy on another device stays on disk. The pack is already on the receiver, so the sender can disconnect. Clean changes and small files appear in the worktree. Blob contents still need **Receive files** or a scheduled download. If changes overlap, check `repo status` and use `repo fetch` to review the incoming history.

Use `repo job list` to see pending metadata work and file transfer totals. Use `repo job list --tag metadata` for metadata alone. A waiting sync shows its last failure and the earliest time the daemon can retry. A sync cancelled after three failures stays visible until the next metadata exchange. A successful exchange clears the row. You can `repo job pause RELPATH`, `repo job resume RELPATH` or `repo job cancel RELPATH`. Resume reuses verified blocks after interruption and checks an already matching destination file. If a different file occupies the path, move it aside and resume.

### Background sync

On Android, tap **Status and commit → Commit and receive missing files**. The app saves the request in the repo, stages your reviewed changes, fetches, commits, pushes and queues missing blobs. You can switch screens or lock the phone. **Fetch**, **Push**, **Sync metadata** and **Receive pending** also run in the background. Recent events shows results, Full log shows individual phases and Repository jobs shows download progress.

The Android daemon keeps the LAN listener open while idle. With no pending work, original TTL or daily schedule, it sets no polling timer. A peer publication wakes the worker. A daily sync can wake the phone on Wi-Fi or Ethernet and catches up when that network returns. TTL cleanup and transfer retries can wait for Android to wake. Unreachable blob transfers back off from 15 seconds to 15 minutes. **Repository jobs → Retry transfer** tries a transfer immediately.

To check battery use on your device, open **Settings → Battery → Battery usage → muh-disk**. For wake-lock durations over an unplugged idle interval, take `adb shell dumpsys batterystats dev.uberdever.muhdisk.nativeapp` readings before and after. Compare the time under `muh-disk:scheduled-peers` and `muh-disk:transfer` with the screen off and the same repos, network and schedule. Android documents how wake locks affect battery life and how alarms behave during sleep. [Wake locks](https://developer.android.com/develop/background-work/background-tasks/awake/wakelock/best-practices) · [Alarms](https://developer.android.com/develop/background-work/services/alarms)

With a running Linux daemon, `muh-disk --async repo commit --receive` requests the same workflow. Use `--async repo fetch`, `--async repo push` or `--async repo blob pull '*.jpg'` for individual steps. The command returns after the daemon saves the request. Use `repo status --summary` for pending work and `repo job list --tag unfinished` for outstanding jobs. Saved requests resume when the daemon runs again. A real integration conflict needs a decision before dependent work continues.

### Observing transfers

```sh
muh-disk repo job list                         # metadata work and counts by tag
muh-disk repo job list --tag unfinished         # unfinished jobs
muh-disk repo job list --tag failed             # latest error for each path
muh-disk repo job list --tag completed --tag acked
muh-disk repo job list --all --sort tag
muh-disk -v repo blob pull                      # live transfer details on stderr
```

A job can have several tags. An unsuccessful attempt awaiting retry is both `failed` and `waiting`. Completed jobs distinguish `acked`, `no-ack`, and `ack-unknown` for older records. Use `repo job list --tag acked` to see receipts for the latest local download attempt. `repo status` omits delivery receipts. Use `-v` or `--verbose` before any CLI command. On Android, **Repository jobs → Filter** selects a tag. **Recent events** keeps outcomes, transfer totals and errors. **Full log** includes operation starts, individual paths and metadata phases.

## File routing

Markdown files ending in `.md` or `.markdown` use Git at any size by default. To route them as blobs, explicitly include `text/markdown`, `text/*`, or `*/*`. After changing existing rules, commit on the device holding the Markdown files and sync.

New repos route `image/*`, `video/*`, `audio/*`, and `application/octet-stream` to blob storage. A file at or above the size threshold also goes to blob storage. The initial threshold is **8 MiB**. Set it with `muh-disk repo update --min-bytes N`, or use `0` to select by MIME alone.

Existing repos keep their saved settings when you upgrade. If `repo update mime list` shows `*/*`, switch to the media defaults on the **source device** holding the files. On Android choose **Repository settings → Manage blob MIME types → Replace rules with media defaults**, then **Status and commit**. On Linux run these commands.

```sh
muh-disk repo update mime set-defaults
muh-disk repo commit
```

This changes only MIME routing. Ordinary commits preserve each known file’s Git or blob representation, even when devices have different MIME rules. An explicit routing change applies once to files present at the next reviewed commit on that device. Run `repo sync` on your other devices to integrate that commit. To change how those devices classify their own future commits, set their local MIME rules too.

To customize the list, use `repo update mime list`, `repo update mime create 'application/pdf'`, `repo update mime update 'audio/*' 'audio/ogg'`, and `repo update mime delete 'application/pdf'`. Quote patterns so your shell passes them to muh-disk literally. On Android, open **Repository settings → Manage blob MIME types**.

## Original files and delivery receipts

Set the original-file retention for each repo. A fresh repo uses **full** (also called **off**). On Android, choose **Full**, **Duration**, or **None** under **Local copy retention** when creating the repo or in **Repository settings → Save repository settings**. On Linux, set the policy at creation with `muh-disk repo create ~/disk --original-ttl 7d`, or change it later using one of these settings.

| CLI setting | Worktree originals | After a verified download |
| --- | --- | --- |
| `muh-disk repo update --original-ttl full` | Keep indefinitely | Issue a delivery receipt |
| `muh-disk repo update --original-ttl 7d` | Eligible for removal seven days after durable staging | Complete the download without a receipt |
| `muh-disk repo update --original-ttl none` | Eligible for removal immediately after durable staging | Complete the download without a receipt |

Expiry applies to unchanged local source files and temporary downloads, including while every peer is offline. Before removing a file, the worker checks that the Git index still contains the pointer for those exact bytes. If another Git command has unstaged or replaced the pointer, the file stays on this device. Run `repo status` for the removal reason. A source retains its staged bytes until it integrates another device’s matching receipt for that path, CID and size. That receipt can reach the source through any trusted peer carrying the Git history.

For example, set the phone and laptop to **7d** and the storage machine to **full**. A transfer between the phone and laptop leaves each source’s stage available, including when the receiver already has matching bytes. The storage machine issues a receipt when you download there. Run `repo sync` on these devices to exchange the receipt. Their workers can then release their stages.

A receipt already issued under full retention remains a promise to retain those exact bytes even if you later enable expiry.

The Linux daemon checks for due work on its five-second tick. The Android service checks while running and catches up after sleep or restart.

## Manage a worktree

```sh
muh-disk repo list
muh-disk -C "$HOME/disk" repo status
muh-disk -C "$HOME/disk" repo update
muh-disk -C "$HOME/disk" repo commit --delete 'photos/removed.jpg'
muh-disk -C "$HOME/disk" repo update laptop
muh-disk -C "$HOME/disk" repo peer list
muh-disk -C "$HOME/disk" daemon status
muh-disk -C "$HOME/disk" daemon stop
```

Run `muh-disk repo update` to see this repo’s settings on this device. To change several together, use e.g. `muh-disk repo update --device laptop --mime 'image/*,video/*' --original-ttl 7d --schedule 21:30`. Settings stay local. Commit on the device holding the files to apply MIME changes to existing content.

`repo status` shows pending sync and the file changes a commit would consider. `repo status --summary` skips the file scan. `repo review` still gives a file-only preview. Neither preview is required to commit.

Review and commit reuse verified file hashes under `.git/muh-disk-native/catalog/`. On storage with reliable change timestamps, unchanged blobs need only a metadata check on later scans. Changed files and files on storage that cannot identify edits reliably are read again. Delete the local `blob-hashes-v1.json` in that directory to force fresh verification.

- If you intentionally removed a file and status shows `missing`, use `muh-disk repo commit --delete 'photos/trip.jpg'`.
- To re-add it, put the file back at that path. When status shows `restored`, use `muh-disk repo commit --restore 'photos/trip.jpg'`.

In Android’s **Status and commit**, use **Select all** or **Clear all** for the whole list of missing and restored files, including those off screen. You can adjust individual checkboxes before committing.

To delete a local copy, tap an added or modified file, then confirm **Delete from this device**. For a re-added file, tap **Delete local copy…** and confirm. This removes the file immediately from this device and keeps the shared deletion record. If the filesystem refreshes the timestamp during deletion, the app verifies the bytes again. To share the re-added file again, select **Restore in repository** and commit.

Repeat each flag for each path, e.g. `muh-disk repo commit --delete one.jpg --delete two.jpg --restore notes.md`. These flags approve individual paths in a normal commit, which also includes other eligible local changes. Missing files stay undecided until you approve deletion.

If the folder was already removed, use the exact path printed by `muh-disk repo list`, for example `muh-disk repo delete --force /home/uber/test2`. This stops its daemon and removes its local registration.

For an existing folder, `muh-disk -C ~/work repo delete` detaches the selected worktree and leaves its files and Git history on disk. Use `repo create` at the same path to re-enroll it. `repo open PATH` adds an existing, enrolled worktree to this user's list. The local path list is under `${XDG_CONFIG_HOME:-$HOME/.config}/muh-disk/native/repos/`. Repo settings and transfer jobs live in `.git/muh-disk-native/state.json` inside the worktree. Repo identity, blocks and Git history also live with the worktree.

Run `muh-disk repo` for everyday commands and `muh-disk repo --help` for the full list. `repo fetch` and `repo push` are available directly inside the repo as **Fetch metadata from peers** and **Push metadata to peers**. Add `--help` to any command for details.

## Diverged histories

`repo fetch` fast-forwards or merges automatically. If it reports a conflict, `repo status` shows the peer ID. Choose one side of the conflicting changes with `muh-disk repo resolve ID local` or `muh-disk repo resolve ID peer`.

You can also act on a peer tip that has already been fetched:

- `muh-disk repo reset ID` replaces local tracked files, the index and the current branch tip with the peer’s revision.
- `muh-disk repo rebase ID` replays local linear commits on top of the fetched peer tip. If replay conflicts, your original checkout stays in place. Local merge commits in the range require using merge integration instead.

Reset and rebase require a clean committed worktree and index. Commit any manual conflict edits first. The old branch tip is retained under `refs/muh-disk/recovery/<old-tip>`. A Git installation can inspect it with `git for-each-ref refs/muh-disk/recovery` and name it with `git branch recovered refs/muh-disk/recovery/<old-tip>`.

## Storage and network

### Manage outgoing stages

`muh-disk repo stage` lists the local copies retained for delivery. Use `repo stage list --all` for ACK releases and manual removals. Add `--filter TEXT` to match part of a filename or folder.

`muh-disk repo stage remove photo.jpg clips/video.mp4` removes the stages for those paths. If the matching original is unavailable and no remote ACK exists, the CLI requires `--force` to discard the possible last copy. Manual removal preserves the worktree and Git metadata. TTL keeps the original until a remote ACK arrives. Other staged paths sharing the same bytes keep their copies.

On Android, open **Staging** inside a repo. Filter by filename, select individual versions or **Select all**, then confirm **Remove selected**. Bulk actions apply to the visible matches. **Show released and removed stages** includes past deliveries.

Each repo fetches full Git history. Outgoing media stages are stored by CID under `.git/muh-disk-native/staging/`. An upgrade starts the TTL clock for eligible older native stages when it migrates them. Stages survive restarts, and partially received blocks can be reused after interruption. Account for both the worktree bytes and the blockstore when choosing free space. Peers connect directly over the LAN using the configured port and mutual TLS. This version exchanges verified IPFS UnixFS blocks over that connection.

## Shared metadata format

Run `muh-disk repo status` or open **Repository settings** on Android to see the shared format version. In **format 2**, every blob pointer, deletion record and delivery receipt starts with a tagged version field inside the S-expression. For example, this deletion record names `abunch.jpg`:

```text
d(v[1B]2[10B]abunch.jpg)
```

The `v` tag marks the version. Its one-byte value is `2`. The next field holds the ten-byte filename. The reader checks the version before interpreting the other fields. A blob pointer has the path, content ID and size after the version. For a test file named `abunch.jpg` containing the three bytes `abc`, the complete record is:

```text
b(v[1B]2[10B]abunch.jpg[59B]bafkreif2pall7dybz7vecqka3zo24irdwabwdi4wc55jznaq75q7eaavvu[1B]3)
```

The shared metadata format is version 2, introduced in **0.1.7**. Format-1 records from 0.1.6 and earlier are incompatible. To keep experimenting with old data, leave the old repo intact, create a fresh repo in a separate folder, copy your original user files into it, and commit and pair again. Use the old release to retrieve any media you still need first. Git history, pointers, and delivery receipts stay with the old repo.

Metadata fetch and publish also check the peer’s declared format. The app release and the device-local state version are independent of the shared format.
