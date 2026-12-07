# Glossary

Repository -- a git repository, with associated directory, rules for
syncing and history preservation; lives wherever

Tasks should be executed in this order: Fetch, Commit, Push.
These are per repo. If one succeeds, and other is pending, other
launches.

New repositories route `image/*`, `video/*`, `audio/*` and
`application/octet-stream` to blob storage. Files at or above the size
threshold (8 MiB by default) also go to blob storage. Git stores the
contents of other files directly. Each repository can edit its rules
or select `*/*` to route every file to blob storage.

# Usecases

## UC0 Login

Brief: User first logins in the app since device setup

Flow

- No auth/auth is needed since every device is protected => fs is protected
and file transfer could be protected via tls too
- System launches a demon to perform pending transfers, goto PullBlobs

## UC1 SetupRepo

Brief: User setups repository on the device

Flow

- User selects "select a directory"
- User selects a directory
- User enters rules for synchronisation
    + select repository path
    + Select local retention for this repo. Full keeps files indefinitely. N days expires the local file N days after successful staging. None makes it eligible immediately after staging.
    + select if staging is needed for files
- System remembers a repo


## UC2 CommitMeta

Brief: User commits changes in the repo

Flow

- User selects "commit repo"
- User goto ConfirmDeletionsOrAdditions, and back
- System stages files worth staging
- If commit task is pending already:
    + discard task
- System queues the following flow as a task:
    - goto FetchMeta, and back
    - On failure:
        + signal a conflict, discard task
        + User goto: ResolveConflits
    - On skip fetch:
        + reenqueue commit task, do when fetch is performed
    - System creates a commit with a generated message locally
    - goto: PushMeta


## UC3 InspectControlDisk

Brief: User controls and inspect syncronization and its options

Flow

- User sees a list of repos
- User edits a repo, goto SetupRepo
- User sees "sync repo" for a repo, goto FetchMeta
    - On failure:
        + goto: ResolveConflicts
    - goto: PushMeta
- User sees "see transfers" for a repo
    + User can do usual operations to a transfer
    + User can initiate transfers, goto: PullBlobs
- User sees "modify blob mime types"
    + User can do CRUD on every mime type that is considered a blob

## UC4 ResolveConflicts

Brief: User resolves conflits on repo sync

- 1: User sees a conflict reason
- If filesystem is to blame:
    + User removes/moves files locally
- User resolves conflicts via raw `git` on the device
- User selects "conflicts are resolved"
- System tries SyncRepo, if failed goto 1:

## UC5 FetchMeta

Brief: System fetches the metadata from other peers

- If fetch task is pending already:
    + discard task
- System resolves peers
- System fetches git changes
- On failure:
    - skip fetch, enqueue task for later
- System tries to fast-forward
- If more changes pending:
    - System tries merge
    - On conflicts goto: ResolveConflicts, mark sync as conflict

## UC6 PullBlobs

Brief: User downloads files from peers into the current repository.

- The user selects **Receive all** to download every blob in the synced
  registry, or selects particular files or a filename pattern. This is a
  manual action. Syncing metadata alone leaves blob transfers idle.
- Save the selected transfers to the local job queue before receiving bytes.
- On app shutdown: transfer and its remembered
- On resume: destination is validated, transfer is proceeded
- On cancel: nothing is cleaned up
- On retry: system puts new file at the destination, no prev cleanup
- If the destination already has the file, verify its content and skip the byte transfer when it matches.
- After a verified download or match, write an ACK to local metadata only if this receiver has full retention for this repo. The next PushMeta shares the ACK.
- Devices with expiry enabled keep staged bytes available after the local file expires. Once a matching ACK reaches them through metadata sync, they may release the staged bytes. Local expiry leaves the Git file record intact.

## UC7 SetupDevice

Brief: User pairs a device into distributed registry

- User selects a repository
- User enters the other device’s address and trusts its identity for this
  repository. Repeat for each direct peer. Each peer also pairs this
  repository on its device.
- User provides (additional settings?)
- goto: FetchMeta, then PushMeta

## UC8 ConfirmDeletionsOrAdditions

Brief: User confirms deletions or back additions of deleted files

- System discovers local paths in the repo
- System discovers paths known to git
- System marks certain paths missing ({known} - {local})
- User marks missing paths as deleted ones
- System records this paths as git deleted
- System marks certain paths readded ({local} - {known}, forall p: p was deleted before)
- User marks readded files as added back
- System records this paths as git added

## UC9 PushMeta

Brief: System publishes metadata to other peers

- If push task is already pending
    + discard task
- System pushes current metadata to all peers
- On inaccessible peer:
    + enqueue publish task, retry later

## UC10 Daily automatic update

- The user sets a daily local time per device and repo. Linux registers its per-user SysVinit service with `daemon install`. Opening the Android app starts the service for enrolled repos.
- When due, wait for the local network and a reachable paired peer. A missed run catches up when those conditions return.
- Fetch metadata, commit new local files only, publish, and pull missing blobs. Preserve staged user changes, locally edited files, unconfirmed deletions and expired copies. Leave disputed paths for manual review while syncing unrelated additions.
- The next metadata push shares delivery receipts. The user can inspect the last run or disable the schedule.

## Registry format history

| Format | Shared metadata | Compatibility |
| --- | --- | --- |
| 1 | S-expression blob pointers, deletion records and delivery receipts | Unmarked native records through app 0.1.5 and records declaring `# muh-disk-format 1` have identical semantics. |
| 2 | Each record’s first child is a version-tagged chunk, `v[1B]2`. The shared record kinds are `b`, `d` and `a`. | App 0.1.7 requires format 2 on all peers. Format-1 repos remain accessible with 0.1.6. |

A change that an older reader cannot interpret safely gets a new format number. Before emitting it, define and test how to read or migrate the previous format. Check a peer’s format before publishing and check the records before moving Git refs. Opening or inspecting an existing repository must preserve its history.

# System Requirements Specification

## Software stack

- Golang
- Linux, android are platforms
- libgit2
- ipfs
- Golang standard lib
- GPL 3.0
- UI on android, CLI with demon (sysvinit friendly) on Linux
- muh-sexpr for metadata for blobs
