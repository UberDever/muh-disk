# File review states

These states apply to notes and blobs. HF means the file exists on disk. NF means it is absent. AF permits either condition at selection.

## Select in RAM

```mermaid
stateDiagram-v2
    UNSTAGED --> STAGED : Stage [HF]
    STAGED --> UNSTAGED : Unstage
    CHANGED --> CHANGED_STAGED : Stage [HF]
    CHANGED_STAGED --> CHANGED : Unstage
    state "PRESENT (discard pending)" as Discard
    CHANGED --> Discard : Discard [HF]
    Discard --> CHANGED : Cancel discard
    PRESENT --> REMOVED_STAGED : Remove [AF]
    REMOVED_STAGED --> PRESENT : Restore (cancel removal)
```

Restore and Unstage have the same effect on a pending removal. Canceling the selection leaves the working file as it was. A tracked blob can be PRESENT while its transfer is pending.

## Submit and commit

```mermaid
stateDiagram-v2
    state "Selection in RAM" as Selection
    state "Submitted Git changes" as Submitted
    state "Working state at new HEAD" as Reviewed
    state "No row" as Absent
    Selection --> Selection : Submit [any mismatch] / report error and keep all choices
    Selection --> Submitted : Submit [all match] / apply selected Git changes
    Selection --> PRESENT : Submit [all match] / apply pending discard to this path
    Submitted --> Reviewed : Commit addition or edit
    Submitted --> Absent : Commit removal [NF]
    Submitted --> UNSTAGED : Commit removal [HF]
    Absent --> UNSTAGED : File created [HF]
```

Submit checks presence, type, size and content hash for the whole selection before applying any action. The success arrows show the outcome for each path in that batch. Commit publishes the submitted note bytes or blob identity. If the owner edits the only copy of a submitted blob, a peer can report that the submitted hash is missing. A matching working file reads PRESENT. A later edit reads CHANGED. After a committed deletion, a file recreated at the same path reads UNSTAGED, even if its bytes are identical.
