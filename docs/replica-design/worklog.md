# Implementation worklog

Historical record through 0.3.16. Record new work in the [development log](../../devlog/log.md).

Version 0.3.16 implements file review, access settings, export diagnostics and scheduled connection retries. Verification results follow the original requirements below.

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

## Investigate sync failures on 11 December 2026

Both replicas ran 0.3.15. Times below are UTC. Each scheduled window lasted ten minutes.

| Window | Phone | Tablet |
| --- | --- | --- |
| 00:00 | Job started at 02:33:45. | Job started at 02:43:45. Both missed the window. |
| 03:00 | Logged serving the committed HEAD at 03:04:37. The scheduled job started at 03:54:59. | Started at 03:02:32. Requested HEAD at 03:03:05. Timed out waiting for HTTP headers at 03:04:35 and closed the repository with over five minutes left. |
| 06:00 | Job started at 06:59:41. | Started at 06:02:32. Six probes timed out through 06:05:14. The export contains no completion event for this attempt. |

- **Scheduled retry.** Trace the HTTP response-header timeout through `retryWindowConnection`. Test a peer that answers after the first request expires while the window is still open. Verify a fresh request, successful checkout, and a single final outcome. The serving event two seconds after timeout does not establish delivery.
- **Late starts and missing outcome.** Determine why Android delayed the phone at all three windows and what ended the tablet’s 06:00 attempt. Compare job deadlines, actual starts, stop reasons and battery policy. Repeat with two sleeping replicas and Unrestricted battery use on both. The device exports do not establish the battery setting or a VPN cause.
- **Manual sync and blobs.** At 02:51 the phone committed three paths locally. Its first sync and its 02:52 retry received connection refused from the tablet’s saved address. Two audio-file transfers also reported errors. Check whether the tablet listener was available at those times, then verify the receiving HEAD and file hashes after a retry. The exports do not confirm receipt.

### Investigation results

- The HTTP client can expire while waiting for HEAD response headers. This timeout did not enter the scheduled connection retry path. The window now probes again after a timeout while discovery is open. Authentication and Git errors still require attention.
- At 02:51 the phone committed three removals. Two separate audio transfers followed canceled removals. The tablet export contains no listener event at 02:51 or 02:52. The phone received connection refused. There is no receipt or hash confirmation for those files in either export.
- The tablet logged another job start at 07:58:31 for the 06:00 slot. The original exports do not identify how its earlier attempt ended. New exports include the last reported job stop and process exit. The job records device conditions at startup.
- An edit after Submit preserves the later working bytes. Commit publishes the submitted note or blob identity. A receiver reports missing content if no source still has the submitted blob hash.

### Verification in 0.3.16

- The race-enabled suite passed. Tests cover a complete selection with one changed path, changes after Submit, a delayed incoming blob, and an audio transfer after connection refusal. Both audio payloads and the receiving Git checkpoint matched.
- A test peer withheld all HEAD response headers for the full 90-second client timeout. The next request in the same window delivered the note. The window recorded one outcome.
- The paired export test rotated both journals, closed one listener, and checked the archived diagnostics, peer fingerprints, checkpoints and retained logs. The signed release APK matched the local build after download from GitHub.
- The historical logs report Android reason 9 when a future job was registered. Android defines this as minimum latency. Those records precede the due time and cannot explain the later delay.
