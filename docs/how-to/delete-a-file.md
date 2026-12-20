# Delete a file across devices

**The local file disappears before you commit.** If you only need more room on your phone, [free up space](free-space.md) instead.

## Phone

1. Open **Trip → Commit → Browse**. Tap the file, then **Remove**.
2. Press **Back** until you reach **Commit**. Tap **Submit** to erase the local file.
3. Select the devices under **Session peers** and tap **Commit**.

## PC

In the shared folder, run `muh-disk repo remove notes.txt`. This erases the local copy. Run `muh-disk repo status` and check that you want to send every staged change.

```sh
muh-disk repo commit && muh-disk repo sync phone
```

After sync, other devices remove matching copies. A different local edit may remain.

[Changed your mind?](recover-a-file.md)
