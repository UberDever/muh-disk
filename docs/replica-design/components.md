# Architecture

Each device holds a local copy (a **replica**) of each repository it shares. Git stores the history. Peers exchange commits and request missing files as content-addressed IPFS blocks over their direct, authenticated connection. Any available replica can integrate changes.

[Use cases](use-cases.md) · [Replica interactions](sequences.md) · [File review states](file-states.md)

```mermaid
flowchart LR
    peer["Paired devices"]
    host["Device listener"]
    access["Device keys and repository permissions"] --> host
    archive["Plain archive directory"]
    subgraph replica["One replica"]
        git["Bare Git registry"]
        sync["Sync loop"]
        transfer["IPFS transfer"]
        store["Local blob files"]
        gc["Manual GC"]
        ttl["Scheduled TTL job"]
        sync <--> git
        job["Android sync window"] --> sync
        sync --> transfer
        transfer --> store
        gc --> git
        gc --> store
        ttl --> store
        ttl --> git
    end
    git <-->|Commits| host
    transfer <-->|Blob bytes| host
    host <-->|Mutual TLS| peer
    ttl -->|Verified copies| archive
```

## Device identity and access

Each installation stores one private key in `identity.pem`. Its private `device.json` holds the name, certificate fingerprint, Wi-Fi port, address book and access list for each local registration. Invitations have the form `address:port#fingerprint`. [Updating a peer’s address](../how-to/connection.md) for the same fingerprint updates all repositories.

The listener checks the paired device and the requested repository ID on each request. A device can list only active repositories shared with it. [Uninstalling on Android](../how-to/replace-phone.md) removes the private device state.

## File storage

| State per replica | Contents |
|---|---|
| Bare Git registry (`.muh-disk/registry.git`) | Inline files, blob pointers, history and the local branch tip (`HEAD`). The Git tree supplies the path. |
| Local checkpoint on disk | `OLD_HEAD` is a private Git ref. It identifies the last commit for which this replica has every required blob. |
| Local files | Each completed blob lives at its usual path. A download writes a temporary file beside its destination, verifies the bytes, then renames it. |
| Repository identity and policy | All replicas share the ID in `.muh-disk/repository-id` and the rules in `.muh-disk/mime-rules`. The receiver copies both on acceptance. Peers verify the rules during sync. |
| Local settings on disk | Repository path, selected peers, UTC sync schedule, last completed window, TTL limit, archive folder, and next archive run on this device. |
| Local blob records on disk | A verified blob's identity, when it arrived on this device, and the paths the app can use to serve it. The replica records locally removed blobs for manual GC. |
| Memory during sync | Target commit ID, remaining work, and active transfer paths. The next sync rebuilds this state. |

At creation, each repository gets its own fixed MIME rules. Android and Linux use the [same extension table](../../internal/replica/mime.types). The defaults treat images, video, audio, PDFs, common archives (ZIP, GZip, TAR, 7z, RAR, XZ and Zstandard) and unknown extensions (`application/octet-stream`) as blobs.

MIME rules select blobs at any size. Other files stay inline up to and including 1 MiB. Larger files and files starting with the reserved prefix `\x00muh-disk/overflow/1\n` use a blob pointer with that prefix. The pointer retains the MIME type. Blob transfer and archive rules apply. If a later version fits inline, Git stores its bytes again.

### Inspect a committed file

This command reads the committed pointer for `/storage/emulated/0/photos/trip/a.jpg`.

```sh
git --git-dir=/storage/emulated/0/photos/.muh-disk/registry.git show HEAD:trip/a.jpg
```

Git stores the pointer under `registry.git/objects/`. Its `muh-sexpr` fields are `version` (3), `sha256`, `size`, `mime` and `manifest` (the content ID of the ordered chunk list). The same command for an inline note returns its text.

Android stores chunk locations and receipt dates in its private files directory under `repositories/<replica-id>/locators/`. These dates survive restarts. A blob without a recorded date starts its local archive clock at first verification. Inline notes stay in Git.

The reader accepts older JSON pointers and unversioned `muh-sexpr` pointers and locators. Garbage collection checks legacy `.muh-disk/blocks` and `.muh-disk/files` caches for data that live blobs still need. See [cleanup and archive checks](use-cases.md).

## Sync and transfer

The replica captures the accepted commit ID as its target. The first sync reads all file nodes. Later syncs compare the trees as in `git diff --name-status OLD_HEAD <target>` and read the target nodes for added, changed or renamed paths.

The replica compares paths, sizes and hashes. A MIME-only change can reuse verified bytes. A peer can serve a block from any matching local copy. If the last copy changes before transfer, the recipient [reports a missing file](../how-to/missing-files.md).

- `HEAD − local` identifies the bytes still needed for checkout.
- `local − HEAD` identifies cleanup candidates subject to the [GC checks](use-cases.md).

After all required blobs reach disk, the replica atomically sets `OLD_HEAD` to the captured target. If interrupted, it rebuilds pending transfers from Git. [Manual cleanup](../how-to/free-space.md#clear-leftovers) can reclaim retired copies later.

### Scheduled sync on Android

The listener runs while the app is open or a [scheduled window](../how-to/automatic-sync.md) is active. An exact alarm starts a temporary foreground service with a notification. If Android denies the alarm or service, the app uses a scheduled job. The app schedules the next UTC boundary before contacting peers.

During a window the app waits for direct Wi-Fi, retries when it returns and probes missing peers every 30 seconds. Two sleeping devices need overlapping windows. The listener can close early once all peers finish. Active transfers can continue past the window while Android permits.

## Logs

The device and each repository keep separate logs, each with up to four 1 MiB segments. The first launch after upgrading from a single log separates earlier events by repository. [Exported ZIPs](../how-to/connection.md#share-logs) include the retained segments and diagnostics for the selected scope.
