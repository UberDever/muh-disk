# muh-disk

Sync a folder between Linux and Android devices on your LAN. Each device has its own Git worktree. A metadata sync exchanges small files, history and media pointers. A separate transfer downloads the media you choose.

## Install

- [Linux CLI for x86-64](https://github.com/UberDever/muh-disk/releases/download/native-0.1.19/muh-disk-linux-amd64.tar.gz)
- [Android APK for ARM64](https://github.com/UberDever/muh-disk/releases/download/native-0.1.19/muh-disk.apk)
- [Releases and checksums](https://github.com/UberDever/muh-disk/releases)

## First sync

1. Create a repo on each device. On Linux, run `muh-disk repo create ~/disk`, then `cd ~/disk` and `muh-disk daemon install` on SysVinit. On Android, grant storage access and create the repo from the dashboard.
2. Exchange invitations and pair both ways. Linux shows the invitation with `muh-disk whoami` and accepts the other device’s invitation with `muh-disk repo peer pair 'HOST:PORT#ID'`. On Android, open **Manage peers** inside the repo.
3. Commit on the source. On the receiver, run `muh-disk repo sync` then `muh-disk repo blob pull`, or tap **Sync metadata with peers** then **Receive files → Receive pending**.

[Linux and Android guide](native/README.md) · [Local builds and releases](native/build/README.md)
