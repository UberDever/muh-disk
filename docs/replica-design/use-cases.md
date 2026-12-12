# muh-disk replica design · Use cases

The phone and tablet share the `photos` repository. A note lives in Git. A photo has a file node in Git and a separate blob.

### UC1 · Commit changes

**Actor and trigger.** The owner reviews the changed paths and requests a commit.

**Main flow**

1. The owner edits ordinary files in the shared repository folder.
2. **Stage all** scans the current repository and selects its local changes in RAM. The owner can change or cancel each choice in **Browse**.
3. **Submit** checks the selected paths and hashes. If one differs, the app keeps the selection for review. Otherwise it applies the choices, including local removals. **Commit** publishes the submitted note bytes and photo nodes.
4. The app starts a sync with the selected peers (UC2).

**Alternative.** The owner can commit offline. An empty commit requests another sync, including another attempt to fetch missing blobs.

### UC2 · Sync replicas

**Actors and trigger.** The owner taps **Commit** or **Sync only** on one device.

**Preconditions.** The owner pairs the devices once. Each device grants the other access to this repository. The receiver accepts the share in a local folder.

Android can also start UC2 during this repository’s UTC sync window. The device opens one listener and checks the authorized peers for each active repository on Wi-Fi. A reachable peer can start the exchange from either end. Local drafts stay in review. The log records the result.

**Main flow**

1. One replica fetches the commits from the available peers. It integrates their changes and publishes the resulting commit to those peers.
2. Each replica reads notes directly from the accepted commit. Each replica fetches its missing blobs in the background.
3. The replica advances its local checkpoint after it has every blob for that commit.

**Alternatives.** If a photo has changed and no peer has its requested hash, the transfer reports the missing photo. The owner resolves Git conflicts before publication. For a file node, the owner selects a version. For a note, the owner can merge the text. Separate groups can each publish a commit. When the groups meet, one replica integrates both histories. After repeated failures, blob transfer stops until the next sync.

### UC3 · Collect unused blobs

**Actor and trigger.** The owner requests garbage collection (GC) on one replica.

**Main flow.** The owner selects **Settings → Garbage collection → Run GC**. GC checks that sync is idle and that `OLD_HEAD == HEAD`. It keeps blobs referenced by HEAD, pending additions, and local edits. It removes verified copies retired on this device. The replica holds the repository lock from the check through removal.

**Alternative.** GC can remove abandoned `.tmp` files during sync. GC and the transfer worker coordinate access to each temporary path. GC skips any path that a transfer owns.

### UC4 · Archive photos after the time limit

**Actor and trigger.** The owner sets a retention period and an archive folder on the tablet. Android starts the job when due. The owner can also run it from **Settings → Archive (TTL)**.

**Main flow**

1. The job selects committed blobs by their time on this tablet. For a 90-day limit, each blob needs 90 days of verified local residence.
2. The job copies each eligible blob to its relative path in the plain directory `photos-history` outside the repository.
3. The job reads the archive copy and verifies its size and SHA-256. It commits a removal only if the current node still refers to those bytes.
4. The tablet keeps the source copy for UC3. The phone receives the removal at the next sync and can delete its matching copy.

**Alternative.** If the source is missing or verification fails, the job keeps the file node. A later run can reuse a verified archive copy.
