# muh-disk replica design · Use cases

The phone and tablet share the `photos` repository. A note lives in Git. A photo has a file node in Git and a separate blob.

### UC1 · Commit changes

**Actor and trigger.** The owner reviews the changed paths and requests a commit.

**Main flow**

1. The owner edits ordinary files in the shared repository folder.
2. **Stage all** stages new, changed, and missing files. In **Browse**, the owner can change that selection by path.
3. The app stages each photo’s file node. The bytes stay at the photo’s path. On commit, the app publishes the staged notes and file nodes to the local Git history.
4. The app starts a sync with the selected peers (UC2).

**Alternative.** The owner can commit offline. An empty commit requests another sync, including another attempt to fetch missing blobs.

### UC2 · Sync replicas

**Actors and trigger.** The owner taps **Commit staged files + sync** or **Sync selected peers** on one device.

**Main flow**

1. One replica fetches the commits from the available peers. It integrates their changes and publishes the resulting commit to those peers.
2. Each replica reads notes directly from the accepted commit. Each replica fetches its missing blobs in the background.
3. The replica advances its local checkpoint after it has every blob for that commit.

**Alternatives.** If a photo has changed and no peer has its requested hash, the transfer reports the missing photo. The owner resolves Git conflicts before publication. For a file node, the owner selects a version. For a note, the owner can merge the text. Separate groups can each publish a commit. When the groups meet, one replica integrates both histories. After repeated failures, blob transfer stops until the next sync.

### UC3 · Collect unused blobs

**Actor and trigger.** The owner requests garbage collection (GC) on one replica.

**Main flow.** GC checks that sync is idle and that `OLD_HEAD == HEAD`. It keeps blobs referenced by HEAD and pending local additions. It removes the remaining completed blobs. The replica holds the repository lock from the check through removal.

**Alternative.** GC can remove abandoned `.tmp` files during sync. GC and the transfer worker coordinate access to each temporary path. GC skips any path that a transfer owns.

### UC4 · Archive photos after the time limit

**Actor and trigger.** The tablet scheduler starts the time-to-live (TTL) job. In this example, the job runs every 90 days.

**Main flow**

1. The job copies each eligible photo to the plain directory `photos-history` outside the repository.
2. The job verifies each archive copy against its file node. The job commits a removal only if the node still refers to the verified photo.
3. The tablet publishes this commit through UC2. The phone receives it at the next manual sync. UC3 can then reclaim its local space.

**Alternative.** If the source is missing or verification fails, the job keeps the file node. A later run can reuse a verified archive copy.
