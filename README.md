# muh-disk 0.4

[Download the latest Android ARM64 APK](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk.apk) · [SHA-256 checksum](https://github.com/UberDever/muh-disk/releases/latest/download/SHA256SUMS)

[Share your first folder](docs/how-to/files-on-multiple-devices.md) · [All how-to guides](docs/how-to/README.md)

### Pair once, then share repositories

1. On both devices, open **Devices** and tap **This device** to copy the invitation. Exchange invitations over a trusted channel. On each device, enter the other device’s name and invitation and tap **Pair device**. A new device has no repository access.
2. On the source device, select devices under **Share with** during creation or open an existing repository and tap **Peers**. Select each device that may read and publish changes.
3. Keep the source online. On the receiver, open **Devices**, select the source and tap **Find shares**. Tap **Accept** for a repository. Choose a folder without a registry, then tap **Accept and sync**. The app copies the repository ID and MIME rules.
4. To connect two receivers directly, pair them and share the same repository with each other in **Peers**. Each device needs only one copy. To revoke access to one repository, use **Peers**. To revoke all access on this device, use **Unpair device**. Both devices keep their existing files.

**Upgrade from 0.3.** Update all devices. The app keeps local files and Git history. Each independent 0.3 folder gets its own ID, even if the names match. Pair devices again. For each repository, choose a source with the changes you want. Accept its share into a new folder on each other device. Keep the old copy until you have checked for local changes and verified the new copy.

### Work with files

Choose **Create repository** or **Attach repository**. Enter a folder under `/storage/emulated/0`, such as `photos`. On GrapheneOS, give Storage Scopes access to that folder. On Android, use **Storage access** to allow all files access. For a repository from build 0.3.0.2, select its detached entry and choose its shared folder.

1. Open a repository. The default grid has two columns. Use **Settings** to change the column count or import a licensed Segoe UI font. The navigation drawer lists repositories and device actions. In landscape it stays on the left.
2. Put files in the folder with your usual apps. Open **Commit**. Tap **Stage all** to scan this repository and select all changes. To select specific files, tap **Browse** and then **Stage** on each file. Tap a file for its actions or a folder’s **…** for batch actions. Use Android Back to return to Commit.
3. **Submit** checks the selected files and applies the selection. **Cancel** clears it. These controls appear while the selection has pending changes. Submitting **Remove** erases the matching local file and stages its Git removal. **Commit** publishes submitted changes. A peer keeps any conflicting local edit.
4. On the Commit screen, select peers for **Commit** or tap **Sync only** to exchange existing commits. An empty peer selection allows a local commit.
5. Open **Transfers** to see pending files grouped by folder. Tap a file for **Cancel** or **Retry**. Tap **OK** to dismiss the actions. Use **…** on a folder for batch actions. Completed files disappear automatically. The sort menu matches Browse. Files without a local modification date come last in date order. **Recent events** shows results and problems. Tap **Full log** for details or **Export logs** to save the rotated logs and diagnostics.

### About and licenses

Open **About** in the Android navigation drawer to check the installed version or copy the project URL. Under **Open-source licenses**, select a component to read its notices offline or copy the full text. The Linux archive includes `LICENSE`, `go-notices.txt`, `libgit2-notices.txt` and `musl-notices.txt`.

### Scheduled sync

Open **Settings → Sync schedule** on each device. Set the UTC start time, the hours between windows, and the listening time in minutes. The defaults open ten-minute windows at 00:00, 06:00, 12:00, and 18:00 UTC. Set the same times on both replicas. **Disable schedule** turns it off for this repository on this device.

In **Grant permissions**, allow **Alarms and reminders** on each device. An exact alarm starts a temporary foreground service with a sync notification. The app schedules the next UTC boundary before contacting peers. If Android denies the alarm or service, the app uses a scheduled job. A late start uses the remaining time in the current window. The app skips expired windows.

Android can start a window with the screen off. During the window, the replica waits for direct Wi-Fi and probes its saved peers. It retries when Wi-Fi returns and checks missing peers every 30 seconds while Wi-Fi is available. The log shows when each scheduled run starts and ends in UTC. It exchanges published commits and transfers missing blobs. Staged edits wait for your next commit. The listener can close early once all peers finish. Active transfers can continue past the discovery window while Android permits. Android can delay or interrupt a job. Two sleeping devices need overlapping windows to meet. If you use Android’s **Force stop**, open the app once to resume its jobs.

Open the repository and tap **Full log** to see its scheduled runs. The **Repositories** screen shows app events, including Android job starts and permission errors.

### GC and archive

In **Browse**, **Pending GC** marks retired bytes still on this device, including copies left by older builds or by an archive. To keep it, tap the file, choose **Stage**, then **Submit** and **Commit** before cleanup. Open **Settings → Garbage collection** and tap **Run GC**. GC removes unused completed blobs when sync is idle and `OLD_HEAD` equals `HEAD`. It can clear abandoned transfer files during sync. It keeps active transfers, pending additions, and local edits.

On the tablet, open **Settings → Archive (TTL)**. Choose a plain folder outside the repository, such as `/storage/emulated/0/photos-history`. Enter the number of days to keep each blob and tap **Save schedule**. Use **Run saved schedule now** for a manual run. These settings apply to this device.

Each blob has its own clock. For a 90-day limit, a photo becomes eligible after the tablet has held its verified bytes for 90 days. The tablet remembers this date across restarts. On upgrade, a blob without a recorded arrival date starts its clock at its first verification. The job preserves relative paths and checks the archive copy before it commits a removal. It leaves inline notes in Git. Other replicas receive the commit on the next sync.

### Storage and transfer

The shared folder holds the photo bytes at their usual paths. Stage all records a photo’s identity. During a download the app writes a temporary file beside the destination, verifies it, and renames it.

One app installation keeps a private device key, a Wi-Fi port, a name and a list of paired devices. The invitation includes the address, port and certificate fingerprint. If the IP changes, pair the new invitation with the same fingerprint once on each other device. This updates all repositories. An uninstall removes private state. Attach the folder again and pair the device.

At creation, enter the MIME types to store as blobs. New repositories store images, video, audio, PDFs, common archives (including ZIP, GZip, TAR, 7z, RAR, XZ and Zstandard) and unknown file types as blobs by default. Other files stay inline in Git up to 1 MiB. Larger files use blob storage. Android and Linux use the same extension table. An unknown extension maps to `application/octet-stream`.

The folder stores its ID in `.muh-disk/repository-id` and its immutable rules in `.muh-disk/mime-rules`. Peers check the rules during sync. A device can use different rules for different repositories.

For example, the photo bytes are at `/storage/emulated/0/photos/trip/a.jpg`. The Git registry is at `/storage/emulated/0/photos/.muh-disk/registry.git`. Read the photo's committed metadata with this command.

```sh
git --git-dir=/storage/emulated/0/photos/.muh-disk/registry.git show HEAD:trip/a.jpg
```

Git stores this record under `registry.git/objects/`. Its `muh-sexpr` fields are `version` (3), `sha256`, `size`, `mime`, and `manifest` (the CID of the ordered chunk list). At a note's path, Git holds the note text. Android keeps the device's chunk locations and receipt dates in its private files directory under `repositories/<replica-id>/locators/`. These dates belong to that replica.

The app can read earlier JSON pointers, unversioned muh-sexpr pointers and locators, and legacy blob caches. GC checks the old `.muh-disk/blocks` and `.muh-disk/files` caches for data that live blobs still need. A peer can serve a committed photo while it has bytes that match its file node. If the last copy changes before a transfer, the transfer reports the photo missing.

The app listens on Wi-Fi while the app is open or a scheduled window is active. Android must permit access to the local network when a VPN is active. Tap **Sync only** on either device to exchange commits. The app remembers the selection for the next tap. After a restart, it rebuilds pending transfers from Git. Completed photos can serve chunks to other peers. Tap **Export logs** in the log window and choose where to save the ZIP. Inside a repository, the ZIP contains its logs and diagnostics, including file paths and peer addresses. On **Repositories**, it contains app events and device diagnostics only. Each log keeps its own four 1 MiB segments. The first launch after an upgrade separates old events by repository. Detach stops the replica and leaves its folder in place. Open the detached or missing entry on **Repositories**, then tap **Forget** on its Attach form. You can then use the same path for a new repository.

### Linux CLI

[Download the Linux amd64 CLI](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk-linux-amd64.tar.gz). Starting with 0.4.7 the executable links musl statically and runs without a system glibc. If your old binary fails to start with a missing `GLIBC_2.38` error, download the archive directly and replace the executable.

Run `muh-disk --version` to check the installed version. Run `muh-disk update` to download the latest archive into the current directory and verify SHA-256. Extract it to replace the executable yourself.

To build on Linux amd64, install Go 1.27.4, Make, GCC, musl-gcc (`musl-tools` on Debian), binutils, CMake, pkg-config and curl. Run `make linux` to produce `build/out/muh-disk` and `build/out/muh-disk-linux-amd64.tar.gz`.

Starting with 0.4.5, use `muh-disk ENTITY ACTION`. Run `muh-disk help` or `muh-disk help repo` for the command list. Put options before the entity or immediately after the action. The default repository folder is the current directory.

#### Pair two devices

Invitations, serving and sync automatically use an active private IPv4 address on a physical LAN adapter. The CLI prefers `192.168.x.x`, then Wi-Fi within the same priority. It skips virtual bridges and tunnels. If no eligible address is available, it warns and listens on loopback. Linux chooses the outgoing address.

To select a specific interface address, use the same `--listen IP` with both `peer invite` and `serve`. This also sets the outgoing source address. Use `--listen 127.0.0.1` for local-only listening.

```sh
muh-disk peer invite
muh-disk peer pair phone "$PHONE_INVITATION"
muh-disk peer list
```

On the phone, open **Devices** and pair this computer with its invitation. Each device must save the other's invitation. If the phone rejects the TLS certificate, check the Linux fingerprint on the phone. Use `muh-disk peer list` to see paired devices and `muh-disk repo peers` to see which ones have access here. If an existing replica lacks access, run `muh-disk repo share phone` in this repository. For a new replica, accept the offer below so both copies have the same repository ID.

#### Receive or share a repository

On the phone, open the repository and grant access under **Peers → Share with**. Keep the phone available while the files transfer. On Linux, select an offered repository by name. Use the full ID if a name is ambiguous.

```sh
muh-disk peer offers
muh-disk peer offers phone
muh-disk --repo ~/nvme/muh/personal repo accept phone personal
cd ~/nvme/muh/personal
muh-disk repo status
muh-disk repo sync phone
```

To share an existing folder from Linux, create its registry and grant the phone access. Stage with no paths to select all changes. Use `repo stage PATH ...` for specific files.

```sh
cd ~/photos
muh-disk repo init
muh-disk repo share phone
muh-disk repo stage
muh-disk repo commit
muh-disk serve
```

Use `repo list` to see registered folders and `repo info` to check local settings. Use `settings name NAME` to rename the device and `settings archive FOLDER DAYS` to set the current repository's archive rule.

#### Unregister a local repository

Use `muh-disk repo deinit [DIR]` with the exact path shown by `muh-disk repo list`, even if the folder has moved or disappeared. Omit `DIR` to use the current directory or select it with `--repo DIR`.

For example, to unregister `~/muh` while keeping `~/muh/personal` registered, stop the server first if it is running. With the systemd user service, run

```sh
systemctl --user stop muh-disk
muh-disk repo deinit "$HOME/muh"
muh-disk repo list
systemctl --user start muh-disk
```

This removes only the local registration. Files, uncommitted edits, `.muh-disk` history and paired devices stay intact. To revoke a peer’s access, use `muh-disk repo unshare PEER` in the repository before unregistering it.

#### Serve in the background with systemd

Use the Linux account that paired the devices. Stop any running `muh-disk serve` with **Ctrl+C**. Run `muh-disk peer invite` and replace `192.168.1.20` below with the address before the first `:`. If your Wi-Fi address changes, update the service and [refresh the invitation](docs/how-to/connection.md).

The example uses the [guide’s install location](docs/how-to/files-on-multiple-devices.md). Here `%h` means your home folder. Adjust the executable path if needed. If you set a custom `XDG_STATE_HOME`, set the same absolute path with `Environment=XDG_STATE_HOME=/path/to/state` under `[Service]`.

```sh
mkdir -p ~/.config/systemd/user
cat > ~/.config/systemd/user/muh-disk.service <<'EOF'
[Unit]
Description=muh disk peer server

[Service]
ExecStart=%h/.local/bin/muh-disk --listen 192.168.1.20 serve
Restart=on-failure
RestartSec=15

[Install]
WantedBy=default.target
EOF
systemctl --user daemon-reload
systemctl --user enable --now muh-disk
systemctl --user status muh-disk
```

A fixed `--listen` address lets systemd retry if the service starts before Wi-Fi connects. With automatic selection, a server started offline can stay on loopback until restarted. For startup before login and after logout, run `loginctl enable-linger "$USER"`. Follow the logs with `journalctl --user -u muh-disk -f`.

The service loads all attached folders in `muh-disk repo list` at startup. The working directory does not affect that list. Each peer can only see repositories shared with it. Check access with `muh-disk --repo ~/photos repo peers`. A missing folder or registry produces a warning. Restore it and restart the service to pick it up again.

Peers initiate sync. Stop it with `systemctl --user stop muh-disk` before using commands that need the device lock, including pairing, commits and manual sync. Run `systemctl --user start muh-disk` afterward. Transfer controls work while serving.

#### Monitor transfers and read logs

While `repo accept`, `repo sync`, or `serve` runs, open a second terminal in the receiving repository. The CLI controls the running process through a private local socket. Completed downloads disappear from the list.

```sh
muh-disk transfer list
muh-disk transfer watch
muh-disk transfer cancel photos/a.jpg
muh-disk transfer retry photos/a.jpg
muh-disk transfer retry --all
```

Cancel and retry take paths relative to the repository or `--all`. Cancellation affects the current session. After exit, `transfer retry --all` resumes pending local checkout from Git without syncing new commits. Keep a source peer online. Stop `serve` before starting another sync.

The CLI writes Recent events to stderr. Use `-v` for the full event stream. Standard output holds command results. The CLI saves separate device and repository logs under `$XDG_STATE_HOME/muh-disk` or `~/.local/state/muh-disk`.

```sh
muh-disk -v repo sync phone
muh-disk log show
muh-disk -v log show
muh-disk log show --device
muh-disk log export ~/personal-logs.zip
```

Export includes all retained log segments for the selected repository. Use `log export --device FILE` for the device log. Logs can contain paths and peer addresses.

### Build

Install Go 1.27.4 or later, CMake, patch, a C compiler, pkg-config, and JDK 21. For Android, set `ANDROID_HOME` and `ANDROID_NDK_ROOT`. Install SDK platform 36, build-tools 36.0.0, and NDK 27.2.12479018.

```sh
make test
make android
```

The build produces a development-signed ARM64 APK at `build/out/muh-disk.apk`. It runs on Android 11 or later and can update earlier 0.3 builds.

Both build targets collect notices from their Go dependency graphs. After building both packages, run `python3 build/test-notices.py` to verify the packaged texts.
