# muh-disk

The native Linux and Android prototype uses libgit2, IPFS UnixFS, and a Go UI. For installation, pairing, and your first transfer, see the [native guide](native/README.md).

A personal disk for Linux and Android. Each device owns a Git worktree. A whole-repository commit stores ordinary files in Git and writes muh-sexpr pointers for configured blob MIME types. Metadata sync goes both ways on demand. The initiating device queues blob delivery and can continue when a peer wakes up.

## Try it on Linux

Install Git and put the released Linux `muh-disk` executable on your PATH. This example uses two local directories as devices.

```sh
muh-disk repo create --device phone --mime 'image/*' --stage=true "$HOME/disk-phone"
muh-disk repo create --device tablet "$HOME/disk-tablet"
muh-disk --repo "$HOME/disk-phone" peer create tablet "$HOME/disk-tablet"
muh-disk --repo "$HOME/disk-tablet" peer create phone "$HOME/disk-phone"

cd "$HOME/disk-phone"
printf '%s\n' hello > note.txt
cp /path/to/your/photo.jpg photo.jpg
muh-disk repo commit
muh-disk repo show .
muh-disk worker once
```

After `repo commit`, the tablet has the note and the photo pointer. After `worker once`, it has the verified photo. Run `muh-disk worker run` under your user account for ongoing delivery. It is a foreground process suitable for a service supervisor or SysV init script. Other processes can commit, sync, and control jobs while it runs.

## Manage local repositories

```sh
muh-disk repo create --device laptop ~/disk
muh-disk repo list
muh-disk repo show ~/disk
muh-disk repo update --stage=false ~/disk
muh-disk repo delete ~/disk
```

On Android, tap **New repository → Create repository** to use **Internal storage → Documents → muh-disk**. You can edit the path or tap **Choose folder** before creating it. It opens immediately. To reopen it later, tap its path on the home screen. Inside the repository, **Status** shows its details and **Repository settings** lets you update or forget it. Forgetting keeps your files and Git history on disk.

## Install on Android

1. Install the APK and Termux in the same Android profile. Open Termux once to initialize it, then return to muh-disk.
2. Tap **Set up Termux → Grant Termux command access** and allow it. If Android skips the prompt, tap **Open muh-disk settings → Permissions → Additional permissions → Run commands in Termux environment → Allow** and return to muh-disk. If external commands are disabled, tap **Enable Termux commands** and select **Termux → .termux → termux.properties** in the Android file picker. This enables external commands for apps you grant Termux command permission.
3. Tap **Install Termux tools**. The app installs its bundled helper for your CPU and requests Git and OpenSSH from Termux’s package repository. For photos or other shared files, tap **Grant shared folder access → Open Termux settings → Permissions**. On GrapheneOS, enable **Storage Scopes** for Termux and add your repository folder.
   When upgrading from 0.2.9, tap **Update Termux tools** on the home screen and again in device setup. The helper scopes Git ownership exceptions to its own commands for the selected shared folder. For incoming SSH sync or standalone Git, open **Repository settings → Trust this folder in Termux Git**. Use **Remove Git trust for this folder** there to revoke the exact entry. Retry **Create repository** for a folder whose first enrollment failed.
4. Go back to **Repositories** and open or create your worktree. Tap **Add peer**, enter the remote IP (or `user@IP`) and tap **Pair via SSH**. Verify the destination’s SSH fingerprint, answer the login or key prompts, and pick a repository if prompted. These dialogs appear inside muh-disk.
5. Inside the repository, tap **Sync now** to exchange committed Git changes and send available media. For new phone files, tap **Review and commit changes**, **Commit reviewed changes**, then **Sync now**. Delivery progress appears in **Delivery jobs**.

## Manage peers and jobs

A peer is a named connection from one worktree to another. Run these commands in the local worktree, or put `--repo DIRECTORY` before the resource name. Use `peer pair` when you know the other device’s IP. It checks SSH access, helps install a key if needed, finds enrolled repositories and saves your choice. Use `peer create` when you already know the exact local or SSH worktree path. It saves that destination directly. Both configure the current repository on this device. On Android these options are **Add peer → Pair via SSH** and **Add peer → Enter a known path manually**.

```sh
muh-disk peer create tablet tablet:/home/me/disk
muh-disk peer list
muh-disk peer show tablet
muh-disk peer update tablet tablet:/home/me/new-disk
muh-disk peer delete tablet
```

Updating or deleting a peer changes future syncs and new deliveries. Existing jobs keep their destination. Use `muh-disk job list` and `muh-disk job cancel ID` to stop one.

## Pair by IP

On each destination, run an SSH server, install `muh-disk` in `~/.local/bin` or on its SSH PATH and enroll a folder. On a Termux destination run `sshd` and set a login password with `passwd` if you use password authentication for the first login.

From your local enrolled worktree, run `muh-disk peer pair 192.168.1.12`. Use `user@IP` for a different SSH login or `--port 8022` before the address for a Termux destination. On Android open the repository, tap **Add peer**, enter the address and tap **Pair via SSH**. muh-disk displays the SSH prompts in the app.

Verify the SSH host fingerprint and sign in when prompted. Pair uses existing unattended SSH access when available. Otherwise it uses `ssh-copy-id` to install a local public key, offering to generate one if needed. For a passphrase-protected key, pairing asks OpenSSH to cache the unlocked key in your current agent. If you have no agent, run `eval "$(ssh-agent -s)"` and retry from that shell. Pair uses the sole enrolled remote folder or asks you to pick one. Run `muh-disk repo sync` to exchange changes. To initiate sync from the second device, pair from that device too.

## Sync two devices

Run `muh-disk device show` on each device. On Android, open **Device setup → Who am I? · IP and peer command** with the matching Termux helper installed. Choose an IP reachable from the other device (usually Wi-Fi). Copy the displayed peer command into the other worktree. On Termux, run `sshd` to accept incoming SSH connections. The suggested SSH configuration uses Termux’s default port 8022. Configure SSH access between your devices. The destination needs Git and `muh-disk` on its noninteractive SSH PATH. Use an SSH host alias for the username, SSH key and port (Termux sshd commonly uses 8022). Verify the host key during your first interactive SSH connection. Both worktrees must be enrolled and use the same branch.

```sh
muh-disk peer create tablet tablet:/absolute/path/to/tablet/worktree
muh-disk repo sync
muh-disk job enqueue
muh-disk repo show .
```

`sync` fetches, fast-forwards or merges, then publishes metadata to reachable peers. An offline peer waits until the next `sync` or `commit`. On conflict, inspect `git status` in the worktree, resolve with Git and run `muh-disk repo sync` again. On Android these commands run in Termux, locally or over SSH.

`job enqueue` queues locally available blobs. The worker sends them in chunks and verifies SHA-256 and size before exposing the final file. Use `job pause ID`, `job resume ID`, `job cancel ID` or `job retry ID` with an ID from `job list`. Resume continues the same attempt. Retry starts a fresh attempt. Cancelled partials and outstanding jobs remain available for manual handling.

## Commit rules and storage

- `repo create --mime 'image/*,video/*'` selects external blobs. Other regular files are stored directly in Git. Type detection uses the filename extension, then the first bytes for unknown extensions. Native Git ignore rules apply to new files. New worktrees use branch `main`.
- `--stage=true` retains a verified source copy under the Git directory. With `--stage=false`, keep the original available until delivery completes. Setup remembers the selected worktree and can update its rules.
- `repo changes --sync` lists missing paths and reappearing deleted files after integrating peers. Use `repo commit --delete 'path'` to confirm removal and `repo commit --restore 'path'` to confirm restoration. Both flags can be repeated. A missing photo on a device that has only metadata stays tracked. Metadata removal leaves existing external payloads and transfer jobs under manual control.
- Git stores pointers in `.muh-disk/blobs/`. Confirmed deletion records in `.muh-disk/deleted/` let a device with shallow history recognize a reappearing file. Use `muh-disk repo commit` for ordinary snapshots. A manual `git add -A` can stage external payloads or unconfirmed removals.
- `--history full`, `none`, or e.g. `30d` controls how much remote history a fresh worktree fetches. `none` fetches the latest snapshot. Later syncs preserve local commits. Re-select `full` and sync with a full peer to deepen a shallow worktree.
- On Android shared storage without file-lock support, processes coordinate using a temporary kernel lock. Repository state stays in the Git directory you chose. Staged bytes, local baselines, jobs and partials live under the Git directory's `muh-disk/` subdirectory. The device-wide repository list is in `$XDG_CONFIG_HOME/muh-disk/repos` (normally `~/.config/muh-disk/repos` in Termux). For a new repository you can choose **Repository options → Separate Git directory** to set the location of both Git metadata and muh-disk’s repository state. Peers publish commits to private Git refs, then fast-forward the receiver’s checked-out branch under its metadata lock. An untracked file, including an ignored file, that blocks an incoming path must be moved before sync can proceed.

## Build locally

From the repository root, use Go 1.27.4 and GNU Make.

```sh
make test linux
./build/muh-disk pointer path/to/file
```

For Android, install JDK 21 and these Android SDK packages with `sdkmanager`:

```sh
sdkmanager "platforms;android-36" "build-tools;36.0.0" "ndk;27.2.12479018"
export ANDROID_NDK_HOME="$ANDROID_HOME/ndk/27.2.12479018"
make android
```

Set `JAVA_HOME` and `ANDROID_HOME` to your JDK and SDK. The Gradle wrapper builds the Go library and packages it in `android/app/build/outputs/apk/debug/app-debug.apk` for ARM64 phones and x86-64 emulators. Open **Inspect a file** to read an Android document through the same pointer code the CLI uses. File inspection is read-only.

## Download builds

Each successful **Build muh-disk** Actions run provides a `muh-disk-<run number>` artifact containing the APK, Linux x86-64 and Termux CLI tarballs, and `SHA256SUMS`. Extract the artifact and run `sha256sum -c SHA256SUMS`. The tarballs preserve the CLI executable bit.

Branch and pull request builds produce debug APKs. Version tags on `master` publish a signed release APK, the Linux and Termux CLIs, and checksums to [GitHub Releases](https://github.com/UberDever/muh-disk/releases).

### Set up Android release signing once

On your own Linux machine, use JDK 21's `keytool` and GitHub CLI signed in with permission to manage this repository's Actions secrets and variables. Generate one signing key for the lifetime of the app. Choose a password at the prompt, save it in your password manager, and back up the encrypted `.p12` file privately. Future APK updates depend on this key.

```bash
umask 077
keydir="$HOME/.local/share/muh-disk/signing"
mkdir -p "$keydir"
keytool -genkeypair -storetype PKCS12 -keystore "$keydir/release.p12" \
  -alias muh-disk -keyalg RSA -keysize 3072 -validity 10000 \
  -dname "CN=muh-disk"
```

In the same shell, register two repository secrets and one public certificate fingerprint. Enter the keystore password again at the `gh secret set MUH_DISK_RELEASE_PASSWORD` prompt.

```bash
repo=UberDever/muh-disk
base64 -w0 "$keydir/release.p12" | gh secret set MUH_DISK_RELEASE_KEYSTORE_BASE64 -R "$repo"
gh secret set MUH_DISK_RELEASE_PASSWORD -R "$repo"
keytool -exportcert -keystore "$keydir/release.p12" -alias muh-disk -file "$keydir/release.der" &&
  gh variable set MUH_DISK_RELEASE_CERT_SHA256 -R "$repo" --body "$(sha256sum "$keydir/release.der" | cut -d' ' -f1)"
```

### Publish a version

Set `versionName` in `android/app/build.gradle.kts` to the release version, increment `versionCode`, and push the changes to `master`. Once its checks pass, tag that commit. For version `0.2.0`:

```bash
git fetch origin master
git tag -a v0.2.0 origin/master -m "muh-disk v0.2.0"
git push origin refs/tags/v0.2.0
```

Actions checks that the tag is on the history of `master` and matches the APK version. It signs the APK, verifies the signing certificate against the registered fingerprint, and publishes the verified downloads.

## License

[GNU General Public License, version 3](LICENSE).
