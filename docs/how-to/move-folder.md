# Move a shared folder to another drive

Finish transfers and [commit your edits](send-changes.md) first. Keep the old copy until the new one works.

## On a Linux PC

1. [Stop serving](automatic-sync.md#device-in-use). Run `muh-disk repo list` and note the old path.
2. In your file manager, show hidden files. Copy the whole folder to the new drive, including **`.muh-disk`**. Check that the files and this hidden folder arrived.
3. Replace the example paths below with yours. The first command unregisters the old path. The second opens the existing repository at the new path.

   ```sh
   muh-disk repo deinit ~/Documents/Trip &&
   muh-disk --repo /mnt/photos/Trip repo status &&
   muh-disk repo list
   ```

4. Check the new path in the list. In the new folder, run `muh-disk repo share phone` for the phone and repeat for each other device. Check any archive settings. Restart `muh-disk serve` and sync from the phone.

## On Android

To move within internal storage, detach the folder as below. Copy it with hidden files included. Choose **☰ → Attach repository**, enter the new path and tap **Attach repository**. Check **Peers** and your schedules.

## Just remove it from the list

Your files and history stay on disk. To revoke access, [stop sharing](share-files.md#stop-sharing) first.

- **PC** — [Stop serving](automatic-sync.md#device-in-use). Use `muh-disk repo deinit ~/Documents/Trip` with the saved path, even if it no longer exists.
- **Phone** — Tap **Trip → Settings → Detach repository → Confirm detach**. To remove the saved entry too, open **Trip · detached → Forget Trip → Confirm forget**.
