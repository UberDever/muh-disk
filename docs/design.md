# Glossary

Repository -- a git repository, with associated directory, rules for
syncing and history preservation

Blob sync -- contrary to regular sync, only git metadata is synced
and payload is transfered asynchronously

# Usecases

## UC0 Login

Brief: user logins in the app

Flow

No login is needed since every device is protected => fs is protected
and file transfer could be protected via tls too

## UC1 SetupRepo

Brief: Setup repository on the device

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
- System resolves peers and fetches changes
- System tries to integrate changes
- On failure:
    + goto: ResolveConflits
- System publishes up-to-date metadata
- System schedules transfers


## UC3 InspectControlDisk

Brief: User controls and inspect syncronization and its options

Flow

- User sees a list of repos
- User edits a repo, goto SetupRepo
- User sees a list of transfers: completed, pending, in-flight
- User controls transfers: cancel, retry, pause; file change is only local
- User sees "integrate changes" for a repo
- On failure:
    + goto: ResolveConflicts

## UC4 ResolveConflicts

Brief: Resolve a conflits on repo sync

- 1: User sees a conflict reason
- User can enter git commands verbatim via some API/UI
- If filesystem is to blame:
    + User removes/moves files locally
- User entrers commands to formally resolve conflicts
- System tries integration with fetch, if failed goto 1:
