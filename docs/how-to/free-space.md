# My phone is running out of space

**Remove** can delete a file on every connected device. Choose what you want to keep first.

## Keep the whole folder on the PC only

1. [Send your latest changes](send-changes.md#from-your-phone). Open the files you care about on the PC. Back them up.
2. [Detach and forget the folder](move-folder.md#just-remove-it-from-the-list) on your phone. Check that it’s gone from **Repositories**.
3. Only now delete the old phone folder with your file manager. The PC copy stays in place.

Want to keep recent photos on the phone? [Archive the older ones on your PC](keep-recent-photos.md).

## Clear leftovers

Open **Trip → Commit → Browse**. Files marked **G** are waiting for cleanup. To keep one in the shared folder, [stage and commit it](send-changes.md#from-your-phone) first.

After transfers finish, open **Trip → Settings → Garbage collection → Run GC**. Check **Events** for the space recovered. Cleanup leaves current shared files alone.

On Linux, run `muh-disk repo gc` in the folder.
