# Queued changes

Status: queued for review. Implementation starts on the owner's instruction. Update this worklog as decisions change.

## Grant permissions

Add a **Grant permissions** section. Show the status of each access the app needs and a button to grant it or open its Android setting. Include **Unrestricted battery use** for scheduled sync. Its effect on two sleeping replicas still needs a test.

## File selection and Submit

**Select in RAM. Submit validates and applies. Commit publishes.** Use the same rules for notes and blobs. For a blob, compare the actual file with the selected content identity. The path alone cannot establish identity.

Keep the observed file state and the selected action separately. On selection, remember whether the file exists and, if present, its type, size and content hash. Stage, Unstage, Discard, Remove and Restore change only the preview until Submit. Unstage cancels that selection and returns to its starting state.

Submit is the first validation point. Recheck all selected paths against their observations before applying any action. On a mismatch, identify the path and the difference, keep the entire selection, and apply nothing. The user can then review or cancel the affected choice. This also covers a file that appears, disappears, or changes at the same path. Do not silently adopt new bytes or auto-unstage.

### Proposed transition table

HF means a file exists. NF means it is absent. AF permits either condition **at selection**. For AF, record which condition was actually observed and validate that condition on Submit.

| Presence | Starting state | Select in RAM | Preview |
| --- | --- | --- | --- |
| HF | UNSTAGED | Stage | STAGED |
| HF | STAGED | Unstage | UNSTAGED |
| HF | CHANGED | Stage | CHANGED_STAGED |
| HF | CHANGED_STAGED | Unstage | CHANGED |
| HF | CHANGED | Discard | PRESENT |
| AF | PRESENT | Remove | REMOVED_STAGED |
| AF | REMOVED_STAGED | Unstage | PRESENT |
| HF | REMOVED | Restore | RESTORE_STAGED |
| AF | RESTORE_STAGED | Unstage | REMOVED |

Discard previews PRESENT. Keep the pending discard distinguishable from an untouched PRESENT path so the user can cancel it before Submit. An external edit can make a preview stale. The user can still cancel a stale choice.

| Submitted change | On commit |
| --- | --- |
| STAGED, CHANGED_STAGED, RESTORE_STAGED | Publish the submitted entry. Recompute the working state against the new HEAD. It is PRESENT if the working file still matches. |
| REMOVED_STAGED | Delete the entry from HEAD. NF yields no row. HF yields UNSTAGED. |

REMOVED is meaningful only while HEAD still tracks the path. Proposed meaning: removal already applied to the Git index by Submit, awaiting commit. Restore can reverse that deletion before commit. Once deletion is committed, a file recreated at the same path starts as UNSTAGED. No removal history is needed. A missing blob on a replica can still be PRESENT in the registry. Its absence alone must never select Remove.

An unlisted action is unavailable. Reaching an unlisted transition in the app is a bug. Detecting a changed filesystem at Submit is an expected validation error.

### Acceptance checks for implementation

- Stage and unstage a new file and an edited tracked file. Each returns to its own starting state.
- Select Discard or Remove, then cancel. Verify the original bytes remain.
- Select multiple files. Edit, delete, or replace one before Submit, including replacement with different bytes of the same size. Also create a file at a path selected while absent. Verify the error, zero applied actions, and the complete selection retained.
- Submit a staged edit, then edit the file again before Commit. Verify which bytes are published for both a note and a blob, and that later edits survive.
- Commit a deletion and recreate the path. Verify it appears as UNSTAGED. Check a tracked blob still awaiting transfer separately.
