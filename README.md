# muh-disk 0.3 for Android

[Download muh disk 0.3.15 for Android ARM64](https://github.com/UberDever/muh-disk/releases/download/v0.3.15/muh-disk.apk) · [SHA-256 checksum](https://github.com/UberDever/muh-disk/releases/download/v0.3.15/SHA256SUMS)

Choose **Create repository** or **Open existing folder**. Enter a folder under `/storage/emulated/0`, such as `photos`. On GrapheneOS, give Storage Scopes access to that folder. On Android, use **Storage access** to allow all files access. For a repository from build 0.3.0.2, tap **Open** beside its name and choose its shared folder.

1. Put files in the folder with your usual apps. In **Commit + sync**, tap **Stage all** to stage additions, edits, and deletions.
2. Tap **Browse** to change the selection. Tap a folder to enter it. Tap a file for its actions. Hold a folder or tap **…** for actions on its files. Use the Android Back gesture or key to leave a menu or screen.
3. In **Peers**, exchange invitations between devices. Tap a saved peer to copy its name, address, fingerprint, or invitation, or to remove it. In **Commit + sync**, select peers and tap **Commit staged files + sync**. Leave the peer list empty for a local commit.
4. Open **Transfers** for progress, retry, and cancel. **Recent events** shows results and problems. Tap **Full log** for connection details, transfer progress, and complete errors. **Export logs** saves the current and rotated logs.

**Remove** erases the tracked file on this device and stages its removal in Git. **Commit + sync** publishes that change. A peer deletes its matching copy and keeps any local edit. **Restore** cancels a staged removal. It can read a note from Git. A photo needs a matching local or peer copy. The log shows the local deletion, the commit, and the incoming deletion separately.

**Delete** erases the selected local files. Both actions clean up empty parent folders. To clear a folder left empty by an older build, open its **…** menu and select **Delete empty folder**. **Unstage** keeps the working copy.

### Scheduled sync

Open **Repository info → Sync schedule** on each device. Set the UTC start time, the hours between windows, and the listening time in minutes. The defaults open ten-minute windows at 00:00, 06:00, 12:00, and 18:00 UTC. Set the same times on both replicas. **Disable schedule** turns it off for this repository on this device.

Android can start a window with the screen off. During the window, the replica waits for direct Wi-Fi and probes its saved peers. It retries when Wi-Fi returns and checks missing peers every 30 seconds while Wi-Fi is available. The log shows when each scheduled run starts and ends in UTC. It exchanges published commits and transfers missing blobs. Staged edits wait for your next commit. The listener can close early once all peers finish. Active transfers can continue past the discovery window while Android permits. Android can delay or interrupt a job. Two sleeping devices need overlapping windows to meet. If you use Android’s **Force stop**, open the app once to resume its jobs.

Open **Full log** to see scheduled runs after you return. **Export logs** includes these events.

### GC and archive

In **Browse**, **Pending GC** marks retired bytes still on this device, including copies left by older builds or by an archive. Use **Add** to keep that file in the repository again. On the repository screen, open **Garbage collection** and tap **Run GC**. GC removes unused completed blobs when sync is idle and `OLD_HEAD` equals `HEAD`. It can clear abandoned transfer files during sync. It keeps active transfers, pending additions, and local edits.

On the tablet, open **Repository info → Archive (TTL)**. Choose a plain folder outside the repository, such as `/storage/emulated/0/photos-history`. Enter the number of days to keep each blob and tap **Save schedule**. Use **Run saved schedule now** for a manual run. These settings apply to this device.

Each blob has its own clock. For a 90-day limit, a photo becomes eligible after the tablet has held its verified bytes for 90 days. The tablet remembers this date across restarts. On upgrade, a blob without a recorded arrival date starts its clock at its first verification. The job preserves relative paths and checks the archive copy before it commits a removal. It leaves inline notes in Git. Other replicas receive the commit on the next sync.

### Storage and transfer

The shared folder holds the photo bytes at their usual paths. Stage all records a photo’s identity. During a download the app writes a temporary file beside the destination, verifies it, and renames it.

Each repository keeps its peer certificate, Wi-Fi port, and trusted peers together in private app storage. Install an update over the current app to keep its pairing. A new Wi-Fi address can change the address in the invitation. Android removes private app data on uninstall. The shared folder survives. Open it again and pair the device.

The file extension selects a fixed MIME type. UTF-8 notes up to 1 MiB use `.txt`, `.md`, `.csv`, `.json`, `.yaml`, `.yml`, `.toml`, or `.xml`. Other files use blob storage. Unknown extensions use `application/octet-stream`.

For example, the photo bytes are at `/storage/emulated/0/photos/trip/a.jpg`. The Git registry is at `/storage/emulated/0/photos/.muh-disk/registry.git`. Read the photo's committed metadata with this command.

```sh
git --git-dir=/storage/emulated/0/photos/.muh-disk/registry.git show HEAD:trip/a.jpg
```

Git stores this record under `registry.git/objects/`. Its `muh-sexpr` fields are `version` (3), `sha256`, `size`, `mime`, and `manifest` (the CID of the ordered chunk list). At a note's path, Git holds the note text. Android keeps the device's chunk locations and receipt dates in its private files directory under `repositories/<replica-id>/locators/`. These dates belong to that replica.

The app can read earlier JSON pointers, unversioned muh-sexpr pointers and locators, and legacy blob caches. GC checks the old `.muh-disk/blocks` and `.muh-disk/files` caches for data that live blobs still need. A peer can serve a committed photo while it has bytes that match its file node. If the last copy changes before a transfer, the transfer reports the photo missing.

The app listens on Wi-Fi when a repository is open in the app or its scheduled window is active. Android must permit access to the local network when a VPN is active. Tap **Sync selected peers** on either device to exchange commits. The app remembers the selection for the next tap. After a restart, it rebuilds pending transfers from Git. Completed photos can serve chunks to other peers. Tap **Export logs** in the log window and choose where to save the ZIP. It contains this device’s current and rotated app logs, including paths and peer addresses. Detach stops the replica and leaves its folder in place. On **Repositories**, tap **Forget** beside a detached or missing repository to remove its entry from this device. You can then use the same path for a new repository.

### Build

Install Go 1.27.4 or later, CMake, patch, a C compiler, pkg-config, and JDK 21. For Android, set `ANDROID_HOME` and `ANDROID_NDK_ROOT`. Install SDK platform 36, build-tools 36.0.0, and NDK 27.2.12479018.

```sh
make test
make android
```

The build produces a development-signed ARM64 APK at `build/out/muh-disk.apk`. It runs on Android 11 or later and can update earlier 0.3 builds.
