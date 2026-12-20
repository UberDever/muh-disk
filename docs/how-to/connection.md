# My devices can’t connect

1. Join the same Wi-Fi. Guest networks can block devices from reaching each other.
2. Keep muh disk open on Android. Under **☰ → Grant permissions**, check **Network permission**. If you use a VPN, allow local network access.
3. On the PC, run `muh-disk serve`. If its invitation starts with `127.0.0.1`, press **Ctrl+C**. Find your Wi-Fi address in network settings. Use it in place of `192.168.1.20` in both `muh-disk --listen 192.168.1.20 peer invite` and `muh-disk --listen 192.168.1.20 serve`.
4. On the phone, open **☰ → Devices → pc**. Compare **Address** and **Fingerprint** with the PC invitation. The fingerprint is the part after `#`.

**Address changed?** If the fingerprint matches, pair the new invitation again under the same label. If the fingerprint changed, verify it directly on the other device before trusting it.

**Bad certificate?** Check that each device saved the other’s invitation. [Stop serving](automatic-sync.md#device-in-use) before running `muh-disk peer list` on the PC. [Pair both ways](files-on-multiple-devices.md#3-pair-your-pc-and-phone), then start serving again.

## The shared folder is missing

Pairing alone gives no access to files.

- **PC** — Stop serving. In the shared folder, run `muh-disk repo peers`. If the phone is missing, run `muh-disk repo share phone`. Restart `muh-disk serve`.
- **Phone** — Tap **Devices → pc → Find shares**. If you see **Accept Trip**, [receive it](files-on-multiple-devices.md#5-get-the-files-on-your-phone). If you see **Open Trip**, tap it and check that **pc** appears under **Shared with**. Tap **pc** under **Share with** to grant access if needed.

## Share logs

Note the time of the failed sync. Logs use UTC and can contain filenames and device addresses. Share privately.

- **Phone** — Open the affected folder → **Full log → Export logs**. For startup problems, export from **Repositories** instead.
- **PC** — In the folder, run `muh-disk -v log show` to read details or `muh-disk log export ~/trip-logs.zip` to save a ZIP.
