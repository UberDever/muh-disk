# I want my files available on multiple devices

- **First device** — your laptop, with a folder called `Trip`.
- **Second device** — your phone, where you want a copy.

Use the Android or Linux instructions for each device. Your originals stay in place.

## 1. Connect both devices to the same Wi-Fi

**Android** — Install the [ARM64 APK](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk.apk). In **☰ → Grant permissions**, allow **Shared storage** and check **Network permission**. Keep the app open.

**Linux** — Download the [amd64 archive](https://github.com/UberDever/muh-disk/releases/latest/download/muh-disk-linux-amd64.tar.gz). Run this in your download folder. Keep the terminal open.

```sh
mkdir -p ~/.local/bin
tar -xzf muh-disk-linux-amd64.tar.gz -C ~/.local/bin muh-disk
export PATH="$HOME/.local/bin:$PATH"
```

## 2. First device · Choose what to share

Replace `Trip` with your folder’s name. Everything inside will be shared. Muh disk calls this folder a **repository**. A **commit** saves a record of your changes.

**Android** — Open **☰ → Create repository**. Enter the existing path, such as `Documents/Trip`. Tap **Create repository**, then **Commit → Stage all → Submit → Commit**.

**Linux**

```sh
cd ~/Documents/Trip &&
muh-disk repo init &&
muh-disk repo stage &&
muh-disk repo commit
```

## 3. Both devices · Exchange invitations

Copy each invitation, including the part after `#`. Send it privately to the other device.

- **Android** — Tap **☰ → Devices → This device**.
- **Linux** — Run `muh-disk peer invite`.

Save the other device’s invitation on **both** devices.

- **Android** — Under **Devices**, set **Device label** to `second` on the first device or `first` on the second. Paste **Device invitation** and tap **Pair device**.
- **Linux** — Paste the full invitation between the quotes. On the first device run `muh-disk peer pair second 'INVITATION'`. On the second run `muh-disk peer pair first 'INVITATION'`.

## 4. First device · Allow reading and editing

**Android** — Open **Trip → Peers**. Tap **second** under **Share with**. It moves to **Shared with**.

**Linux** — Leave the server running through step 6.

```sh
muh-disk repo share second && muh-disk serve
```

## 5. Second device · Receive the files

Choose a new or empty folder.

**Android** — Open **☰ → Devices → first → Find shares → Accept Trip**. Check the destination. Tap **Accept and sync**. Watch **Transfers** until the list clears.

**Linux**

```sh
muh-disk peer offers first
muh-disk --repo ~/Trip repo accept first Trip
```

Open a file in the new folder. If `Trip` never appeared, check both invitations and the first device’s sharing settings.

## 6. Second device · Send a change back

Save a new file named `packing.txt` inside the copy.

**Android** — Open **Trip → Commit → Stage all → Submit**. Select **first** under **Session peers**, then tap **Commit**.

**Linux**

```sh
cd ~/Trip &&
muh-disk repo stage packing.txt &&
muh-disk repo commit &&
muh-disk repo sync first
```

Open `packing.txt` on the first device. Press **Ctrl+C** to stop `muh-disk serve` if you started it.

**Another device?** Repeat steps 3–5 with the first device, replacing `second` with a new label.
