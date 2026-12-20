# Update muh disk

Finish transfers first. Update the app in place so you keep your paired devices.

## Phone or tablet

1. Tap **☰ → Update app**.
2. If Android asks, allow installs from muh disk. Return and tap **Update app** again.
3. Confirm the update. Reopen muh disk and check **☰ → About**.

## Linux PC

[Stop serving](automatic-sync.md#device-in-use). Open a terminal in Downloads and run `muh-disk update`. It checks the download and prints the saved filename.

If you [installed the app in your home folder](files-on-multiple-devices.md#1-connect-your-pc-and-phone-to-the-same-wi-fi), replace the example filename with the one it printed.

```sh
tar -xzf muh-disk-v0.4.9-linux-amd64.tar.gz -C ~/.local/bin muh-disk &&
muh-disk --version
```

Check the version and restart serving if needed.

**Coming from 0.3?** Pair again. [Bring both copies together](combine-folders.md) and check your files before deleting the old folder.
