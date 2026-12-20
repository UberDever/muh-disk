# I lost or replaced my phone

## Remove the old phone

Do this on **each** device paired with the old phone. Unpairing stops future syncs with that device. Files already on the phone stay there.

- **PC** — [Stop serving](automatic-sync.md#device-in-use). Run `muh-disk peer list`, check the old phone’s label, then run `muh-disk peer unpair phone`.
- **Tablet** — Open **☰ → Devices → phone → Unpair device → Confirm unpair**.

## Set up the replacement

1. Check that the files you need open on the PC or tablet. Changes that existed only on the lost phone are unavailable.
2. Install muh disk on the new phone. [Pair with the PC and accept each folder](files-on-multiple-devices.md#3-pair-your-pc-and-phone). If your tablet has the files, [pair the two Android devices](start-on-phone.md#copy-to-an-android-tablet) with the tablet sharing.
3. Check **Transfers**, open a few files, then check your [sync times](automatic-sync.md).

**Reinstalled on the same phone?** If the folder still contains `.muh-disk`, use **☰ → Attach repository**. Pair again and [restore access](connection.md#the-shared-folder-is-missing).
