# I deleted something by accident

**Pause before syncing.** If another device still has the file, take it offline and copy the file outside the shared folder. A scheduled sync could remove it.

## I used Remove in muh disk

- **Before Submit** — In **Browse**, tap the file, then **Restore**. To clear all pending choices, tap **Cancel** on the Commit screen.
- **After Submit, before Commit** — On the phone, open **Commit → Browse**, tap the file → **Restore**, go back and tap **Submit**. On the PC, run `muh-disk repo restore notes.txt`.

Restore cancels a pending removal. A photo may need to download again from a device that still has it. Check the actual file.

## I deleted it in another app

Check that app’s trash. Put the file back at its original path before using **Stage all**, which can include deletions.

## I already committed the deletion

Copy the file back from your backup, archive or another device, then [stage, commit and sync](send-changes.md). Muh disk can’t rebuild photos or videos from history alone.

<details>
<summary>Recover a small text note on Linux using Git</summary>

If your latest commit deleted a plain text note, run this inside the shared folder to display its previous contents.

```sh
git --git-dir=.muh-disk/registry.git show HEAD~1:notes.txt
```

If you see the note, save the text back to `notes.txt`. If you see file metadata, look for a saved copy instead.

</details>
