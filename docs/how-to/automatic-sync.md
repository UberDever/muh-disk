# Sync while my phone is asleep

Scheduled sync exchanges **committed** changes and downloads missing files. You still [choose and commit your edits](send-changes.md).

## Set a time

1. On Android, open **☰ → Grant permissions → Alarms and reminders**. Allow access if prompted.
2. Open **Trip → Settings → Sync schedule**. For four checks a day, use the defaults.

   | Setting | Value |
   | --- | --- |
   | Start UTC | `00:00` |
   | Wake every (hours) | `6` |
   | Listen for (minutes) | `10` |

3. Tap **Save schedule** or **Save and enable schedule**. Check the next time shown.
4. For a tablet, set the same times there. For a PC, keep it awake and listening.

Both devices need the same Wi-Fi during the window. Times are UTC. A phone waking at 06:08 has two minutes left in the 06:00 window. After 06:10 it waits until 12:00.

## Keep your PC available

Run `muh-disk serve` and leave the terminal open. Your phone starts each sync. To start listening at login, use the [systemd setup](../../README.md#serve-in-the-background-with-systemd).

## Device in use

While the PC is serving, you can edit files and watch transfers. To pair, stage, commit or start a sync on the PC, press **Ctrl+C** in the server terminal. Run `muh-disk serve` again afterward.

If you set up the background service, use `systemctl --user stop muh-disk` and `systemctl --user start muh-disk` instead. To turn off startup too, run `systemctl --user disable --now muh-disk`.

## If nothing arrived

- Try [Sync only](send-changes.md#sync-only) with both devices awake. If that fails, [check the connection](connection.md).
- Check **Full log** for the folder and for **Repositories**. Compare the UTC times on both devices.
- After **Force stop**, reopen the app. If Android keeps delaying sync, check **Grant permissions → Unrestricted battery use**. Allowing it may use more battery.

Android can miss a window. Use **Disable schedule** to stop automatic checks for this folder.
