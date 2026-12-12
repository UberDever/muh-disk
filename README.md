# muh-disk 0.3

[Download the latest Android ARM64 APK](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk.apk) · [SHA-256 checksum](https://github.com/UberDever/muh-disk/releases/latest/download/SHA256SUMS)

Choose **Create repository** or **Attach repository**. Enter a folder under `/storage/emulated/0`, such as `photos`. On GrapheneOS, give Storage Scopes access to that folder. On Android, use **Storage access** to allow all files access. For a repository from build 0.3.0.2, select its detached entry and choose its shared folder.

1. Open a repository. The default grid has two columns. Use **Settings** to change the column count or import a licensed Segoe UI font. The navigation drawer lists repositories and device actions. In landscape it stays on the left.
2. Put files in the folder with your usual apps. Open **Commit**. Tap **Stage all** to scan this repository and select all changes. To select specific files, tap **Browse** and then **Stage** on each file. Tap a file for its actions or a folder’s **…** for batch actions. Use Android Back to return to Commit.
3. **Submit** checks the selected files and applies the selection. **Cancel** clears it. These controls appear while the selection has pending changes. Submitting **Remove** erases the matching local file and stages its Git removal. **Commit** publishes submitted changes. A peer keeps any conflicting local edit.
4. In **Peers**, tap **This replica** to copy its invitation. Exchange invitations on both devices. Tap a saved peer for its details. On the Commit screen, select peers for **Commit** or tap **Sync only** to exchange existing commits. An empty peer selection allows a local commit.
5. Open **Transfers** for progress, retry, and cancel. **Recent events** shows results and problems. Tap **Full log** for details or **Export logs** to save the rotated logs and diagnostics.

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

Each repository keeps its peer certificate, Wi-Fi port, and trusted peers together in private app storage. Install an update over the current app to keep its pairing. A new Wi-Fi address can change the address in the invitation. Android removes private app data on uninstall. The shared folder survives. Open it again and pair the device.

At creation, enter the MIME types to store as blobs. New repositories store images, video, audio, PDFs, common archives (including ZIP, GZip, TAR, 7z, RAR, XZ and Zstandard) and unknown file types as blobs by default. When adding a replica to an existing repository, copy its saved rules at creation. An empty list puts all supported files inline in Git. Inline files have a 1 MiB limit. Include a file’s MIME type in the blob list to transfer larger files of that type. Android and Linux use the same extension table. An unknown extension maps to `application/octet-stream`.

The immutable list lives in `.muh-disk/mime-rules`. Invitations include its fingerprint. Each peer also checks the rules on the connection. Repositories created before 0.3.19 retain their original extension rules and pair with other legacy repositories. To create another replica for one of them, enter `legacy` in the MIME field or pass `-mime legacy` to the CLI at creation.

For example, the photo bytes are at `/storage/emulated/0/photos/trip/a.jpg`. The Git registry is at `/storage/emulated/0/photos/.muh-disk/registry.git`. Read the photo's committed metadata with this command.

```sh
git --git-dir=/storage/emulated/0/photos/.muh-disk/registry.git show HEAD:trip/a.jpg
```

Git stores this record under `registry.git/objects/`. Its `muh-sexpr` fields are `version` (3), `sha256`, `size`, `mime`, and `manifest` (the CID of the ordered chunk list). At a note's path, Git holds the note text. Android keeps the device's chunk locations and receipt dates in its private files directory under `repositories/<replica-id>/locators/`. These dates belong to that replica.

The app can read earlier JSON pointers, unversioned muh-sexpr pointers and locators, and legacy blob caches. GC checks the old `.muh-disk/blocks` and `.muh-disk/files` caches for data that live blobs still need. A peer can serve a committed photo while it has bytes that match its file node. If the last copy changes before a transfer, the transfer reports the photo missing.

The app listens on Wi-Fi when a repository is open in the app or its scheduled window is active. Android must permit access to the local network when a VPN is active. Tap **Sync only** on either device to exchange commits. The app remembers the selection for the next tap. After a restart, it rebuilds pending transfers from Git. Completed photos can serve chunks to other peers. Tap **Export logs** in the log window and choose where to save the ZIP. Inside a repository, the ZIP contains its logs and diagnostics, including file paths and peer addresses. On **Repositories**, it contains app events and device diagnostics only. Each log keeps its own four 1 MiB segments. The first launch after an upgrade separates old events by repository. Detach stops the replica and leaves its folder in place. Open the detached or missing entry on **Repositories**, then tap **Forget** on its Attach form. You can then use the same path for a new repository.

### Linux CLI

Run `make linux` on Linux amd64. The binary is `build/out/muh-disk`. Use `muh-disk help` for the command list. It defaults to the current folder and a loopback listener. Supply the computer’s Wi-Fi IP for a LAN session.

```sh
muh-disk -repo ~/photos init
muh-disk -repo ~/photos -listen 192.168.1.20 invite
muh-disk -repo ~/photos pair tablet "$TABLET_INVITATION"
muh-disk -repo ~/photos stage
muh-disk -repo ~/photos commit
muh-disk -repo ~/photos -listen 192.168.1.20 sync
```

Pair the Linux invitation on the tablet too. Keep one peer listening while the other syncs. On Linux, `serve` listens until interrupted. A successful `sync` waits for local and remote checkouts. A repository accepts one CLI process at a time. Stop `serve` before issuing another command for that repository. Private state and rotated logs live under `$XDG_STATE_HOME/muh-disk`, or `~/.local/state/muh-disk` by default.

### Build

Install Go 1.27.4 or later, CMake, patch, a C compiler, pkg-config, and JDK 21. For Android, set `ANDROID_HOME` and `ANDROID_NDK_ROOT`. Install SDK platform 36, build-tools 36.0.0, and NDK 27.2.12479018.

```sh
make test
make android
```

The build produces a development-signed ARM64 APK at `build/out/muh-disk.apk`. It runs on Android 11 or later and can update earlier 0.3 builds.
