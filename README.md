# muh-disk 0.3 for Android

[Download the ARM64 preview APK](https://github.com/UberDever/muh-disk/releases/download/v0.3.0-preview.4/muh-disk.apk) · [SHA-256 checksum](https://github.com/UberDever/muh-disk/releases/download/v0.3.0-preview.4/SHA256SUMS)

Choose **Create repository** or **Open existing folder**. Enter a folder under `/storage/emulated/0`, such as `photos`. On GrapheneOS, give Storage Scopes access to that folder. On Android, use **Storage access** to allow all files access. For a preview 2 repository, tap **Open** beside its name and choose its shared folder.

1. Put files in the folder with your usual apps. In **Commit + sync**, tap **Stage all** to stage additions, edits, and deletions.
2. Tap **Browse** to change the selection. Tap a folder to enter it. Tap a file for its actions. Hold a folder or tap **…** for actions on its files. Use the Android Back gesture or key to leave a menu or screen.
3. In **Peers**, exchange invitations between devices. In **Commit + sync**, select the peers and tap **Commit staged files + sync**. Leave the peer list empty for a local commit.
4. Open **Transfers** for progress, retry, and cancel. The bottom log shows recent events. Tap **Full log** for details.

**Remove** stages a registry removal and keeps the local file. **Delete** deletes the local file and stages its removal if Git tracks it. **Restore** cancels a removal and restores missing bytes from the committed version. **Unstage** keeps the working copy.

### Storage and transfer

The shared folder holds ordinary files. Its hidden `.muh-disk` directory holds Git history, IPFS blocks, and verified blobs. Android removes the app’s private device identity, peer settings, and staging data on uninstall. The shared folder survives. Open it again and pair the device.

The file extension selects a fixed MIME type. UTF-8 notes up to 1 MiB use `.txt`, `.md`, `.csv`, `.json`, `.yaml`, `.yml`, `.toml`, or `.xml`. Other files use blob storage. Unknown extensions use `application/octet-stream`.

The app uses libgit2 to integrate commits. A blob node stores its MIME type, size, SHA-256, and the CID of a chunk manifest. Replicas exchange raw IPFS blocks over a pinned TLS connection. Each receiver verifies the block CIDs and the complete file before it advances its local Git checkpoint.

The app listens while its process runs. Tap **Sync selected peers** on either device to exchange commits. The app remembers the selection for the next tap. After a restart, it rebuilds pending transfers from Git and reuses verified blocks. Tap **Export logs** in the log window and choose where to save the ZIP. It contains this device’s current and rotated app logs, including paths and peer addresses. Detach stops the replica and leaves its folder in place.

### Build

Install Go 1.25 or later, CMake, patch, a C compiler, pkg-config, and JDK 21. For Android, set `ANDROID_HOME` and `ANDROID_NDK_ROOT`. Install SDK platform 36, build-tools 36.0.0, and NDK 27.2.12479018.

```sh
make test
make android
```

The build produces a development-signed ARM64 APK at `build/out/muh-disk.apk`. It runs on Android 11 or later. It can update earlier 0.3 previews.
