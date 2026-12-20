# My files are on my phone

[Install muh disk](files-on-multiple-devices.md#1-connect-your-pc-and-phone-to-the-same-wi-fi) on both devices. Keep them on the same Wi-Fi and leave the phone app open.

## Choose a folder on your phone

If `Trip` already appears in muh disk, skip to your PC or tablet below.

1. Open **☰ → Create repository**. Set **Repository folder** to the folder containing your files, such as `Documents/Trip` under `/storage/emulated/0`. Use **Storage access** if Android denies access.
2. Keep the default [file types](../replica-design/components.md#file-storage). If you’ve already paired a device, you can select it under **Share with**. Tap **Create repository**.
3. Open **Commit → Stage all → Submit → Commit**. This records the files on your phone.

## Copy to a Linux PC

[Pair your PC and phone](files-on-multiple-devices.md#3-pair-your-pc-and-phone) once. On the phone, open **☰ → Trip → Peers**. If **pc** appears under **Share with**, tap it.

On the PC, list the available folders, then accept `Trip` into a new or empty folder named `Holidays`.

```sh
muh-disk peer offers phone &&
muh-disk --repo ~/Holidays repo accept phone Trip &&
cd ~/Holidays
```

Open a file in **Home → Holidays**. [Send a change back](send-changes.md#from-your-pc) from the same terminal.

## Copy to an Android tablet

1. On both devices, tap **☰ → Devices → This device**. Send each full invitation privately to the other device.
2. On the phone, enter `tablet` under **Device label**, paste the tablet’s invitation and tap **Pair device**. Repeat on the tablet with `phone` and the phone’s invitation.
3. **Phone** — Open **☰ → Trip → Peers**. Tap **tablet** under **Share with**.
4. **Tablet** — Open **☰ → Devices → phone → Find shares → Accept Trip**. Pick a new or empty folder and tap **Accept and sync**.

Watch **Transfers** on the tablet. Open a file in the new folder.
