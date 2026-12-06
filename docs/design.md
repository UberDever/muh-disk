# Glossary

Repository -- a git repository, with associated directory, rules for
syncing and history preservation; lives wherever

Blob sync -- contrary to regular sync, only git metadata is synced
and payload is transfered asynchronously

# Usecases

## UC0 Login

Brief: User logins in the app

Flow

No login is needed since every device is protected => fs is protected
and file transfer could be protected via tls too

## UC1 SetupRepo

Brief: User setups repository on the device

Flow

- User selects "select a directory"
- User selects a directory
- User enters rules for synchronisation
    + select a git repo
    + select history: full, N days, none
    + select mime types for blob sync
    + select is staging is needed for files
- System remembers a repo


## UC2 CommitRepo

Brief: User commits changes in the repo

Flow

- User selects "commit repo"
- goto SyncRepo, and back
- goto ConfirmDeletionsOrAdditions, and back
- On failure:
    + goto: ResolveConflits
- System creates a commit with a generated message locally
- System publishes up-to-date metadata
- System for all files do: TransferFile


## UC3 InspectControlDisk

Brief: User controls and inspect syncronization and its options

Flow

- User sees a list of repos
- User edits a repo, goto SetupRepo
- User sees "transfer repo", forall files goto TransferFile
- User sees a list of transfers: completed, pending, in-flight
- User controls transfers: cancel, retry, pause
- User sees "integrate changes" for a repo, goto SyncRepo
- On failure:
    + goto: ResolveConflicts

## UC4 ResolveConflicts

Brief: User resolves conflits on repo sync

- 1: User sees a conflict reason
- If filesystem is to blame:
    + User removes/moves files locally
- User resolves conflicts via raw `git` on the device
- User selects "conflicts are resolved"
- System tries SyncRepo, if failed goto 1:

## UC5 SyncRepo

Brief: System syncs the repository

- System resolves peers
- System fetches git changes
- System tries to fast-forward
- If more changes pending:
    - System tries merge
    - On conflicts goto: ResolveConflicts, mark sync as conflict

## UC6 TransferFile

Brief: System asynchronously transfers files TO the destination

- System transfers a file
- On app shutdown: transfer and its remembered
- On resume: destination is validated, transfer is proceeded
- On cancel: no destination is cleaned up
- On retry: system puts new file at the destination, no prev cleanup
- On file present, identity being equal on source and dest: skip

## UC7 SetupDevices

- Brief: User setups devices for the disk network

- User enters device identity
- User provides (additional settings?)

## UC8 ConfirmDeletionsOrAdditions

- Brief: User confirms deletions or back additions of deleted files

- System discovers local paths in the repo
- System discovers paths known to git
- System marks certain paths missing ({known} - {local})
- User marks missing paths as deleted ones
- System records this paths as git deleted
- System marks certain paths readded ({local} - {known}, forall p: p was deleted before)
- User marks readded files as added back
- System records this paths as git added

# System Requirements Specification

## Software stack

- Golang, Kotlin
- Linux, android are platforms
- Git
- Golang standard lib
- Jetpack Compose, gomobile bind
- GPL 3.0
- UI on android, CLI with demon (sysvinit friendly) on Linux
