# muh-disk replica design · Replica interactions

### Pair two devices and share repositories

```mermaid
sequenceDiagram
    actor Owner
    participant P as Phone
    participant T as Tablet
    Owner->>P: Save the tablet invitation
    Owner->>T: Save the phone invitation
    loop Each repository
        Owner->>P: Share with tablet
        T->>P: Find shares over mutual TLS
        P-->>T: Send authorized names, IDs and MIME rules
        Owner->>T: Accept and select a folder
        T->>T: Save ID and rules and allow the phone
        T->>P: Sync this repository by ID
    end
```

### Commit on the phone and sync with the tablet

```mermaid
sequenceDiagram
    actor Owner
    participant P as Phone
    participant T as Tablet
    Owner->>P: Select a note and a photo, then Submit
    P->>P: Verify both files and save the note and photo node
    Owner->>P: Commit submitted changes and sync
    P->>T: Request local commits
    T-->>P: Send local commits
    P->>P: Integrate both histories
    opt Git reports a conflict
        P->>Owner: Show both revisions
        Owner->>P: Resolve the conflict
    end
    P->>T: Publish the integrated commit
    T->>T: Capture the target commit and select missing blobs
    T->>P: Request the photo through IPFS
    P-->>T: Send photo bytes
    T->>T: Verify size and hash of the .tmp file
    T->>T: Rename it atomically to the final path
    T->>T: Advance OLD_HEAD to the target after all transfers finish
```

During scheduled sync, the phone can open its listener before the tablet wakes. When the tablet opens its window, it probes the phone and starts the same exchange using published commits. Each device records the result in its log.

### Retry after a disconnect

```mermaid
sequenceDiagram
    participant T as Tablet
    participant P as Phone
    P-->>T: Send part of a blob, then disconnect
    T->>T: Retry with backoff, then stop at the retry limit
    Note over T: OLD_HEAD still points to the last complete sync
    P->>T: Request Git changes on manual sync
    T->>T: Compare OLD_HEAD with the new target
    T->>T: Reuse completed blobs and fetch missing blobs
    T->>T: Save the target as OLD_HEAD after verification
```

A new commit also triggers this retry. An empty commit suffices because the tablet compares the target with its own checkpoint.

### Archive on the tablet while the phone is offline

```mermaid
sequenceDiagram
    participant T as Tablet
    participant A as photos-history
    participant P as Phone
    T->>T: Select blobs that have spent 90 days on this tablet
    T->>A: Copy an eligible photo
    A-->>T: Read back the archive bytes
    T->>T: Verify the archive against the file node
    T->>T: Remove the node in Git if its hash still matches
    P->>T: Request Git changes on manual sync
    T-->>P: Send the removal commit
    P->>P: Integrate the removal and finish sync
    P->>P: Delete the matching local photo, or keep a local edit
    T->>T: On manual GC, remove the retired tablet copy
```
