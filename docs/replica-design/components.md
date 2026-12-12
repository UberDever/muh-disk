# muh-disk replica design · Components

The app uses Git for file nodes and IPFS for blob transfer. Each device runs one replica per repository. The owner can select any available replica to integrate Git changes for a sync.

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

Each installation stores one key in `identity.pem`. Its private `device.json` holds the name, certificate fingerprint, Wi-Fi port, address book and access list for each local registration. The listener checks the paired device and the requested repository ID on each request. A paired device can list only the active repositories that allow it access.

| State per replica | Contents |
|---|---|
| Git repository on disk | Inline files, file nodes, history, and the local branch tip (`HEAD`). The Git tree supplies the path. Its `muh-sexpr` blob pointer holds the SHA-256, byte size, MIME type, and chunk manifest CID. |
| Local checkpoint on disk | `OLD_HEAD` is a private Git ref. It identifies the last commit for which this replica has every required blob. |
| Local files on disk | The replica keeps each completed blob at its local path. Downloads use a sibling temporary file until verification. Local additions stay available until commit. |
| Repository identity and policy | All replicas share the ID in `.muh-disk/repository-id` and the rules in `.muh-disk/mime-rules`. The receiver copies both on acceptance. Peers verify the rules during sync. |
| Local settings on disk | Repository path, selected peers, UTC sync schedule, last completed window, TTL limit, archive folder, and next archive run on this device. |
| Local blob records on disk | A verified blob's identity, when it arrived on this device, and the paths the app can use to serve it. The replica records locally removed blobs for manual GC. |
| Memory during sync | Target commit ID, remaining work, and active transfer paths. The next sync rebuilds this state. |

At the start of sync, copy the accepted commit ID into memory as the target. On first sync, read every file node at the target commit. On later syncs, compare the two trees with `git diff --name-status OLD_HEAD <target>`.
Read the target nodes for added, changed, or renamed paths.

Compare entries by path, byte size, and content hash. Two photos can have the same path and size across commits but different hashes.

- `HEAD − local` lists the entries whose required bytes the replica still needs.
- `local − HEAD` lists local entries eligible for manual GC after the checks in UC3.

MIME rules select blobs at any size. Other files stay inline up to and including 1 MiB.
Larger files use a blob pointer with the binary prefix `\x00muh-disk/overflow/1\n`.
The same rule applies to input that starts with this reserved prefix.
The pointer retains the MIME type. Blob transfer and TTL rules apply.
If a later version fits inline, Git stores its bytes again.

A change to MIME type alone updates the node in Git. The replica can reuse the verified bytes.
After all required blobs reach disk, atomically set `OLD_HEAD` to the target captured at the start. Manual GC reclaims unused bytes later. See the [use cases](use-cases.md), [replica interactions](sequences.md), and [file review states](file-states.md).
