# muh-disk 0.3 for Android

[Download the ARM64 preview APK](https://github.com/UberDever/muh-disk/releases/download/v0.3.0-preview.1/muh-disk.apk) · [SHA-256 checksum](https://github.com/UberDever/muh-disk/releases/download/v0.3.0-preview.1/SHA256SUMS)

Create a repository on each device. In **Peers**, copy the invitation from each device to the other. Both replicas must be able to reach the listed address and port. If the invitation shows `DEVICE-IP`, replace it with the device’s LAN address.

1. Open **Commit + sync**. Enter a repository path, then choose a file or enter a note.
2. Select the files and tap **Stage**. Select the peers for this session. With no peers selected, the commit stays local.
3. Tap **Commit staged files + sync**. Each selected replica reads notes from Git and requests missing blobs.
4. Open **Transfers** to check progress, retry a transfer, or cancel it. The bottom log shows recent events. **Full log** includes individual file and block operations.

**Discard** drops the selected drafts. **Git remove** stages the removal of committed entries. Both actions preserve the source file on the device. **Save selected file to device** exports a note or verified blob through the Android file picker.

### Storage and transfer

Each repository has private app storage, a device name, a Git registry, and its own peer list. Imports use the destination extension to select a fixed MIME type. UTF-8 notes up to 1 MiB use `.txt`, `.md`, `.csv`, `.json`, `.yaml`, `.yml`, `.toml`, or `.xml`. Other files use blob storage. Unknown extensions use `application/octet-stream`.

The app uses libgit2 to integrate commits. A blob node stores its MIME type, size, SHA-256, and the CID of a chunk manifest. Replicas exchange raw IPFS blocks over a pinned TLS connection. Each receiver verifies the block CIDs and the complete file before it advances its local Git checkpoint.

The app listens while its process runs. It checks the last selected group when peers return. After a restart, it rebuilds pending transfers from Git and reuses verified blocks. Recent events stay in memory. Detach stops the replica and retains its private files. Select **Reattach** in the repository list to open it again. Android removes private files when you uninstall the app.

### Build

Install Go 1.25 or later, CMake, patch, a C compiler, pkg-config, and JDK 21. For Android, set `ANDROID_HOME` and `ANDROID_NDK_ROOT`. Install SDK platform 36, build-tools 36.0.0, and NDK 27.2.12479018.

```sh
go install gioui.org/cmd/gogio@v0.10.3
make test
make android
```

The build produces a development-signed ARM64 APK at `build/out/muh-disk.apk`. It runs on Android 11 or later. This build uses its own app ID and storage.
