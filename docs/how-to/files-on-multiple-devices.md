# I want my files available on multiple devices

Copy a folder from your Linux PC to your Android phone, then send a change back. The originals stay on your PC.

[Files already on your phone?](start-on-phone.md) · [Files on both?](combine-folders.md)

## 1. Connect your PC and phone to the same Wi-Fi

**Phone** — Download and open the [Android app](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk.apk). Tap **Install**. In **☰ → Grant permissions**, allow **Shared storage** and check **Network permission**. On GrapheneOS, give Storage Scopes access to your folder. Keep muh disk open.

**PC** — Download the [Linux app](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk-linux-amd64.tar.gz) for an Intel or AMD PC. In your file manager, right-click inside Downloads and choose **Open in Terminal**. Paste these lines.

```sh
mkdir -p ~/.local/bin &&
tar -xzf muh-disk-linux-amd64.tar.gz -C ~/.local/bin muh-disk &&
export PATH="$HOME/.local/bin:$PATH"
```

Keep using this terminal. If a new terminal says `muh-disk: command not found`, repeat the last line.

## 2. Choose a folder on your PC

**Everything in the folder will be shared.** Muh disk calls the folder a **repository**. A **commit** records its contents.

Replace `Documents/Trip` with the folder’s location under Home. Keep the quotes for names like `Summer Trip`.

```sh
cd "$HOME/Documents/Trip" &&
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

## 4. Share the folder from your PC

```sh
muh-disk repo share phone && muh-disk serve
```

Leave this running while you use your phone. The phone can now read and edit the folder.

## 5. Get the files on your phone

1. Open **☰ → Devices → pc → Find shares**.
2. Tap **Accept Trip** (or your folder’s name). Under **Repository folder**, enter a new or empty folder such as `Documents/Trip`.
3. Tap **Accept and sync**. Open **Transfers** to track large files as they sync.
4. Open a file in the new folder.

If the folder never appears, [check the connection and sharing permissions](connection.md).

## 6. Send a change back from your phone

Save a new file named `notes.txt` in the folder on your phone. In muh disk, open **Trip → Commit → Stage all → Submit**. Select **pc** under **Session peers**, then tap **Commit**.

**PC** — Open `notes.txt` in the original folder. Press **Ctrl+C** in the terminal to stop serving when you’re done.

**Next time**, [send your changes](send-changes.md) or [set up automatic sync](automatic-sync.md).

## Add another device

Set up the new device as in step 1. On the original PC, stop serving with **Ctrl+C** and stay in the shared folder.

**Android** — Repeat steps 3–5. On the PC, replace `phone` with a new label such as `tablet` in both the pairing and sharing commands.

To sync the phone and tablet directly, [pair them](start-on-phone.md#copy-to-an-android-tablet) using steps 1–2. In **Trip → Peers** on each, share with the other. Both can use their existing copies.

**Linux** — Run `muh-disk peer invite` on both computers. Exchange invitations as in step 3.

1. **New computer** — Run `muh-disk peer pair pc 'PC_INVITATION'`.
2. **Original PC** — Run `muh-disk peer pair laptop 'LAPTOP_INVITATION'`, then `muh-disk repo share laptop && muh-disk serve`.
3. **New computer** — Run `muh-disk --repo ~/Holidays repo accept pc Trip`. Here `~/Holidays` is a new or empty folder on the laptop. `Trip` is the folder offered by the PC.

**New computer** — Create or edit `notes.txt` in `Holidays`. Keep the original PC serving. **Commit** saves locally. **Sync** sends the change back.

```sh
cd ~/Holidays &&
muh-disk repo stage notes.txt &&
muh-disk repo commit &&
muh-disk repo sync pc
```
