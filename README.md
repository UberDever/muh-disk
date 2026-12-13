# muh-disk 0.4

[Download the latest Android ARM64 APK](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk.apk) · [SHA-256 checksum](https://github.com/UberDever/muh-disk/releases/latest/download/SHA256SUMS)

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

### Scheduled sync

Open **Settings → Sync schedule** on each device. Set the UTC start time, the hours between windows, and the listening time in minutes. The defaults open ten-minute windows at 00:00, 06:00, 12:00, and 18:00 UTC. Set the same times on both replicas. **Disable schedule** turns it off for this repository on this device.

Android can start a window with the screen off. During the window, the replica waits for direct Wi-Fi and probes its saved peers. It retries when Wi-Fi returns and checks missing peers every 30 seconds while Wi-Fi is available. The log shows when each scheduled run starts and ends in UTC. It exchanges published commits and transfers missing blobs. Staged edits wait for your next commit. The listener can close early once all peers finish. Active transfers can continue past the discovery window while Android permits. Android can delay or interrupt a job. Two sleeping devices need overlapping windows to meet. If you use Android’s **Force stop**, open the app once to resume its jobs.

Open the repository and tap **Full log** to see its scheduled runs. The **Repositories** screen shows app events, including Android job starts and permission errors.

### GC and archive

In **Browse**, **Pending GC** marks retired bytes still on this device, including copies left by older builds or by an archive. Use **Add** to keep that file in the repository again. Open **Settings → Garbage collection** and tap **Run GC**. GC removes unused completed blobs when sync is idle and `OLD_HEAD` equals `HEAD`. It can clear abandoned transfer files during sync. It keeps active transfers, pending additions, and local edits.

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

[Download the Linux amd64 CLI](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk-linux-amd64.tar.gz) or run `make linux` to build `build/out/muh-disk`. Run `muh-disk --version` to check the installed CLI and `muh-disk help` for the command list. Commands use the current folder unless you supply `-repo`.

Run `muh-disk update` to download the latest Linux release to the current directory. The command verifies the archive against the release’s `SHA256SUMS` and saves a versioned file such as `muh-disk-v0.4.4-linux-amd64.tar.gz`. It leaves existing files and your installed executable in place. You can run it outside a repository.

By default Linux chooses the outgoing address for each peer. The listener stays on loopback. For LAN invitations and incoming connections, supply the computer’s own Wi-Fi address with `-listen`. This also sets the outgoing source address for that command.

```sh
muh-disk -listen 192.168.1.20 invite
muh-disk pair tablet "$TABLET_INVITATION"
muh-disk devices
muh-disk -repo ~/photos init
muh-disk -repo ~/photos share "$TABLET_ID"
muh-disk -repo ~/photos stage
muh-disk -repo ~/photos commit
muh-disk -listen 192.168.1.20 serve
```

Pair the Linux invitation on the tablet too. Use the ID from `devices` for `TABLET_ID`. The `serve` command opens all attached repositories. Each device sees only the repositories you share with it.

To receive a repository, ask the sender to share it with this computer. Use the name you saved when pairing or the full fingerprint from `muh-disk devices`. If two devices have the same name, use the fingerprint.

```sh
muh-disk offers
muh-disk offers tablet
muh-disk -repo ~/notes accept tablet "$REPOSITORY_ID"
muh-disk -listen 192.168.1.20 -repo ~/notes sync
```

`offers` queries all paired devices and prints the device ID, label, repository ID and repository name. An offline peer produces a warning. A query fails if no device answers. `offers tablet` prints only the repository ID and name. Use that repository ID for `accept`. Keep the sender online while the files transfer.

Linux allows one CLI process per device. Stop `serve` before another command. Private state and rotated logs live under `$XDG_STATE_HOME/muh-disk`, or `~/.local/state/muh-disk` by default.

### Build

Install Go 1.27.4 or later, CMake, patch, a C compiler, pkg-config, and JDK 21. For Android, set `ANDROID_HOME` and `ANDROID_NDK_ROOT`. Install SDK platform 36, build-tools 36.0.0, and NDK 27.2.12479018.

```sh
make test
make android
```

The build produces a development-signed ARM64 APK at `build/out/muh-disk.apk`. It runs on Android 11 or later and can update earlier 0.3 builds.
