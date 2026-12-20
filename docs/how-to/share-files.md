# Share a few files with someone else

Whoever you invite can read the folder’s history and send changes, including deletions. Share only with someone you trust.

**For just a few files**, copy them into a new folder called `Weekend` outside your other shared folders. [Create a repository on your PC](files-on-multiple-devices.md#2-choose-a-folder-on-your-pc) or [phone](start-on-phone.md#choose-a-folder-on-your-phone). Changes to these copies leave your originals alone.

## Share a folder

[Pair your devices](files-on-multiple-devices.md#3-pair-your-pc-and-phone) once. For [two Android devices](start-on-phone.md#copy-to-an-android-tablet), follow steps 1–2. Label Sam’s device `sam`. Have Sam label yours `alex`.

| Who | On Android | On Linux |
| --- | --- | --- |
| You | Under **Weekend → Peers → Share with**, tap **sam**. Keep the app open. | In the folder, run `muh-disk repo share sam && muh-disk serve`. |
| Sam | Open **Devices → alex → Find shares → Accept Weekend**. Choose an empty folder and tap **Accept and sync**. | Run `muh-disk --repo ~/Weekend repo accept alex Weekend`. |

## Stop sharing

- **Phone** — Open **Weekend → Peers → sam → Stop sharing**.
- **PC** — [Stop serving](automatic-sync.md#device-in-use) and run `muh-disk repo unshare sam` in the folder.

Sam keeps existing copies. Repeat on any other device sharing that folder with Sam. To revoke access to every folder, [unpair the device](replace-phone.md#remove-the-old-phone).
