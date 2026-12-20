# Keep older photos on my PC and recent ones on my phone

[Share your phone’s photo folder with your PC](start-on-phone.md). Choose `DCIM/Camera` for the whole camera roll. [Commit new photos](send-changes.md#from-your-phone) as you take them. Scheduled sync only sends committed files.

**Each device removes matching photos when it syncs**, including your phone if you shared the camera roll. The rule also covers videos, PDFs, ZIPs and other large files in that folder.

## Keep 90 days of photos

The clock starts when muh disk verifies the file on the **device keeping the archive**. A five-year-old photo received today gets 90 days.

**PC** — Open a few photos on the PC. [Stop serving](automatic-sync.md#device-in-use). In the shared photo folder, set the rule once. Choose an archive outside all shared folders.

```sh
muh-disk settings archive ~/Pictures/Photo-history 90
```

1. Run `muh-disk repo archive` whenever you want to move older photos.
2. Open the archived photos in `~/Pictures/Photo-history`. Back up that folder to another drive.
3. [Sync with your phone](send-changes.md#sync-only).

**Using a tablet instead?** Set up a backup first. Open **Photos → Settings → Archive (TTL)**. Choose a separate folder, enter `90` and tap **Save schedule**. Android can start immediately. Use **Run saved schedule now** for a manual check or **Disable schedule** to stop future runs.

## After archiving

Subfolders stay intact. Muh disk reuses an identical archive copy. If the same path holds different contents, it keeps both files in place and logs a warning.

Once you’ve checked the archive and sync has finished, [clear leftovers](free-space.md#clear-leftovers) on the device holding the archive.
