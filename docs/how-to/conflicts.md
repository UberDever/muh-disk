# I changed the same file on two devices

If sync reports **Git conflict**, check the filenames. Copy any versions you want to keep outside the shared folder first.

## Resolve on your phone

Open **Trip → Commit**. Under **Session peers**, select the PC. Scroll to **Git conflict**.

- **Keep local changes** keeps the phone’s version of every conflict.
- **Use peer changes** keeps the PC’s version of every conflict.
- **Edit merged note**, when available, lets you combine the phone text with **Peer text**. **Save merged notes** keeps the phone’s version of any remaining conflicts.

The app syncs your choice. Open the file on both devices.

## Resolve on your PC instead

Keep the phone app open. In the shared folder, run **one** command for all conflicts with the phone.

| Keep | Command |
| --- | --- |
| PC versions | `muh-disk repo resolve phone local` |
| Phone versions | `muh-disk repo resolve phone peer` |

If you need both versions, [add the saved copy](send-changes.md) under a different name.
