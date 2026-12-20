# Update muh disk

Finish transfers first. Update the app in place so you keep your paired devices.

## Phone or tablet

1. Tap **☰ → Update app**.
2. If Android asks, allow installs from muh disk. Return and tap **Update app** again.
3. Confirm the update. Reopen muh disk and check **☰ → About**. You can also copy the project link or read [license notices](../build.md#license-notices) there.

## Linux PC

[Stop serving](automatic-sync.md#device-in-use). Open a terminal in Downloads and run `muh-disk update`. It checks the download and prints the saved filename.

If you [installed the app in your home folder](files-on-multiple-devices.md#1-connect-your-pc-and-phone-to-the-same-wi-fi), replace the example filename with the one it printed.

```sh
tar -xzf muh-disk-v0.4.9-linux-amd64.tar.gz -C ~/.local/bin muh-disk &&
muh-disk --version
```

Check the version and restart serving if needed.

**Missing `GLIBC_2.38`?** [Download and install the Linux app directly](files-on-multiple-devices.md#1-connect-your-pc-and-phone-to-the-same-wi-fi). Versions from 0.4.7 onward bundle musl and run without system glibc.

## Upgrading from 0.3

Update all devices. Your files and history stay in place, but each independent folder gets a separate ID. Pair again and [bring both copies together](combine-folders.md) before deleting the old folder.

For 0.3.0.2 on Android, open the detached entry and choose its shared folder.
