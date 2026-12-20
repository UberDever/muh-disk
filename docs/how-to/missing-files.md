# Sync finished but files are missing

A folder update can arrive before the photos and videos finish downloading.

1. On the device with the original, open the file. Check that the latest changes were [committed](send-changes.md).
2. On the receiving phone, open **Trip → Transfers**. Completed files disappear. As in **Browse**, sorting by date puts files without a local date last.
3. Check **Trip → Settings** for the folder path. Open that location in your file manager.

## Resume a download

Keep the device with the original online.

- **Phone** — Under **Transfers**, tap a file to **Cancel** a download or **Retry** a failed or cancelled one. Tap **OK** to dismiss the actions or **…** on a folder to act on several files. For an empty list, try [Sync only](send-changes.md#sync-only).
- **PC** — While receiving, open a second terminal in the folder. Run `muh-disk transfer list`, then `muh-disk transfer retry map.jpg` with the listed path. After the original command exits, `muh-disk transfer retry --all` resumes pending downloads.

## Still missing?

**Kept local change** means muh disk protected a different local version. Save a separate copy before deciding which version to keep.

If the original was edited or deleted before it transferred, the old version may be unavailable. [Recover a copy](recover-a-file.md) or commit the new version on the device that has it.

If older photos disappeared together, check the [archive folder](keep-recent-photos.md). Otherwise [check both logs](connection.md#share-logs).
