# Send my changes to another device

Save your edits in the shared folder. **Stage** picks changes. **Commit** records everything submitted, including earlier choices. **Sync** exchanges committed changes both ways.

## From your phone

On the PC, run `muh-disk serve` and leave it running. For a tablet, keep muh disk open.

1. Open **Trip → Commit** on your phone.
2. Tap **Stage all** to scan the folder, including deletions. For just a few files, open **Browse**, tap each file and choose **Stage**. Use **…** for a whole folder. Press **Back** until you return to **Commit**.
3. Check the count and tap **Submit**. If a file changed during selection, tap **Cancel** and select again.
4. Check the submitted count. To leave a file out, open **Browse**, tap the file → **Unstage**, go back and tap **Submit**.
5. Under **Session peers**, select **pc** or your tablet. Tap **Commit** to record and send. The app remembers your choices.

## From your PC

Keep muh disk open on the phone. [Stop serving](automatic-sync.md#device-in-use) on the PC. In the shared folder, replace `notes.txt` with your filename. For all changes, including deletions, omit the filename.

```sh
muh-disk repo stage "notes.txt" && muh-disk repo status
```

**Stop on any error.** Check the staged files, including earlier selections. To leave a draft out, run `muh-disk repo unstage "Personal draft.txt"` with its name. When the list looks right, send the changes.

```sh
muh-disk repo commit && muh-disk repo sync phone
```

## Sync only

To get updates without sending a draft, leave it uncommitted. Keep private files outside the shared folder.

- **Phone** — With the PC serving, open **Trip → Commit**, tick **pc** under **Session peers** and tap **Sync only**.
- **PC** — Keep the phone app open and [stop serving](automatic-sync.md#device-in-use). In the shared folder, run `muh-disk repo sync phone`.

Already committed? The next sync can send it, including a [scheduled sync](automatic-sync.md).
