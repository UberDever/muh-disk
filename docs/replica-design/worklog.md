# Queued changes

Status: queued for review. Implementation starts on the owner's instruction. Update this worklog as decisions change.

## Grant permissions

Add a **Grant permissions** section. Show the status of each access the app needs and a button to grant it or open its Android setting. Include **Unrestricted battery use** for scheduled sync. Its effect on two sleeping replicas still needs a test.

## File selection and Submit

**Select in RAM. Submit validates and applies. Commit publishes.** Use the same rules for notes and blobs. For a blob, compare the actual file with the selected content identity. The path alone cannot establish identity.

Keep the observed file state and the selected action separately. On selection, remember whether the file exists and, if present, its type, size and content hash. Stage, Unstage, Discard, Remove and Restore change only the preview until Submit. Unstage cancels that selection and returns to its starting state.

Submit is the first validation point. Recheck all selected paths against their observations before applying any action. On a mismatch, identify the path and the difference, keep the entire selection, and apply nothing. The user can then review or cancel the affected choice. This also covers a file that appears, disappears, or changes at the same path. Do not silently adopt new bytes or auto-unstage.

Restore cancels a pending removal and returns the preview to PRESENT. A committed deletion leaves no row when the file is absent. A file recreated at that path is UNSTAGED. See the [file review state diagrams](file-states.md).

An unlisted action is unavailable. Reaching an unlisted transition in the app is a bug. Detecting a changed filesystem at Submit is an expected validation error.

### Acceptance checks for implementation

- Stage and unstage a new file and an edited tracked file. Each returns to its own starting state.
- Select Discard or Remove, then cancel. Verify the original bytes remain.
- Select multiple files. Edit, delete, or replace one before Submit, including replacement with different bytes of the same size. Also create a file at a path selected while absent. Verify the error, zero applied actions, and the complete selection retained.
- Submit a staged edit, then edit the file again before Commit. Verify which bytes are published for both a note and a blob, and that later edits survive.
- Commit a deletion and recreate the path. Verify it appears as UNSTAGED. Check a tracked blob still awaiting transfer separately.

## Log export diagnostics

The 0.3.15 ZIP contains the current and rotated device logs. Identity, settings and addresses can appear in individual events. Add a UTC-stamped snapshot to each export so two devices can be compared after those events rotate out.

- For each registered repository, include the repository and replica names, folder, public peer fingerprint, configured port, current listener address and status. List saved peers with their names, public fingerprints and last known addresses.
- Include HEAD, OLD_HEAD, pending transfer counts, sync settings (enabled, UTC start, interval and window length), the last processed slot, and TTL settings including the archive folder.
- Include app and Android versions, storage access, battery optimization status, app standby bucket, Wi-Fi availability, and the next Android job and its pending reasons where available. Mark unavailable values explicitly.
- Keep event timestamps. A battery or network reading taken at export describes that moment. Use timestamped job and listener events to diagnose an earlier window.
- Write selected diagnostic fields. Exclude private keys, credentials, note contents and blob data.

Acceptance check: export from two paired replicas after log rotation, with one listener offline. Match each peer by public fingerprint and compare settings and checkpoints using the snapshots alone. Verify that the ZIP still contains the retained logs and contains no private keys or file payloads.
