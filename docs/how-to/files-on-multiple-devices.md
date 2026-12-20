# I want my files available on multiple devices

Copy a folder from your Linux PC to your Android phone, then send a change back. The originals stay on your PC.

## 1. Connect your PC and phone to the same Wi-Fi

**Phone** — Install the [ARM64 APK](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk.apk). In **☰ → Grant permissions**, allow **Shared storage** and check **Network permission**. Keep the app open.

**PC** — Download the [amd64 archive](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk-linux-amd64.tar.gz). Run this in your download folder. Keep using the same terminal.

```sh
mkdir -p ~/.local/bin
tar -xzf muh-disk-linux-amd64.tar.gz -C ~/.local/bin muh-disk
export PATH="$HOME/.local/bin:$PATH"
```

## 2. PC · Choose a folder

Replace `~/Documents/Trip` with your folder’s path. Everything inside will be shared. Muh disk calls this folder a **repository**. A **commit** records its contents.

```sh
cd ~/Documents/Trip &&
muh-disk repo init &&
muh-disk repo stage &&
muh-disk repo commit
```

## 3. Pair your PC and phone

Send each invitation privately. Include the entire line, even the part after `#`.

1. **PC** — Run `muh-disk peer invite`. Send the invitation to your phone.
2. **Phone** — Open **☰ → Devices**. Enter `pc` under **Device label**, paste the PC’s invitation into **Device invitation**, then tap **Pair device**.
3. **Phone** — Tap **This device** to copy the phone’s invitation. Send it to your PC.
4. **PC** — Replace `PHONE_INVITATION` below with the phone’s invitation. Keep the quotes.

```sh
muh-disk peer pair phone 'PHONE_INVITATION'
```

## 4. PC · Let your phone read and edit the folder

```sh
muh-disk repo share phone && muh-disk serve
```

Leave this running while you use your phone.

## 5. Phone · Get the files

1. Open **☰ → Devices → pc → Find shares**.
2. Tap **Accept Trip** (or your folder’s name). Choose a new or empty folder.
3. Tap **Accept and sync**. Open **Transfers** to track large files as they sync.
4. Open a file in the new folder.

If the folder never appears, check that the PC is still running `muh-disk serve` and both devices saved each other’s invitations.

## 6. Phone · Send a change back

Save a new file named `notes.txt` in the folder on your phone. In muh disk, open **Trip → Commit → Stage all → Submit**. Select **pc** under **Session peers**, then tap **Commit**.

**PC** — Open `notes.txt` in the original folder. Press **Ctrl+C** in the terminal to stop serving when you’re done.

## Add another device

Set up the new device as in step 1. On the original PC, stop serving with **Ctrl+C** and stay in the shared folder.

**Android** — Repeat steps 3–5. On the PC, replace `phone` with a new label such as `tablet` in both the pairing and sharing commands.

**Linux** — Run `muh-disk peer invite` on both computers. Exchange invitations as in step 3.

1. **New computer** — Run `muh-disk peer pair pc 'PC_INVITATION'`.
2. **Original PC** — Run `muh-disk peer pair laptop 'LAPTOP_INVITATION'`, then `muh-disk repo share laptop && muh-disk serve`.
3. **New computer** — Run `muh-disk --repo ~/Trip repo accept pc Trip`. Use a new or empty destination and replace the final `Trip` with the shared folder’s name.
