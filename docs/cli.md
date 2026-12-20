# Linux CLI reference

`muh-disk [options] ENTITY ACTION [arguments]`

Run `muh-disk help` for the command list, `muh-disk help repo` for a group or `muh-disk help repo accept` for one action. This syntax applies to 0.4.5 and later.

Options go before the entity or directly after the action, before its arguments.

| Option | Effect |
| --- | --- |
| `--repo DIR` | Select a repository folder. Defaults to the current directory. |
| `--listen IP` | Bind the listener and outgoing connections to this local address. |
| `-v` | Write the full event stream to stderr. By default only recent events appear. Command results go to stdout. |

`muh-disk version` and `muh-disk --version` print the installed version. `muh-disk update` downloads a verified archive to the current directory. See [installing the update](how-to/update.md#linux-pc).

## Offline guides

Run `muh-disk howto` to list topics. Open one by number (`muh-disk howto 1`) or name (`muh-disk howto send-changes`). Search with `muh-disk howto sync`.

On Android, tap **☰ → How-to guides**.

## Devices and repositories

`PEER` accepts a device label or fingerprint. `REPO` accepts an offered name or repository ID. Use the full fingerprint or ID for ambiguous names.

| Command after `muh-disk` | Scope |
| --- | --- |
| `settings show` · `settings name NAME` | Inspect the local name and state directory or rename this device. |
| `peer invite` · `peer pair NAME INVITATION` | [Pair devices](how-to/files-on-multiple-devices.md#3-pair-your-pc-and-phone) once per installation. |
| `peer list` · `repo peers` | List all paired devices or only those with access to this folder. |
| `peer offers [PEER]` · `repo accept PEER REPO` | List offers from one or all devices. [Accept a share](how-to/start-on-phone.md#copy-to-a-linux-pc) into the selected folder. |
| `repo share PEER` · `repo unshare PEER` | [Change access](how-to/share-files.md) for this repository. |
| `peer unpair PEER` | [Remove a device](how-to/replace-phone.md#remove-the-old-phone) across all local repositories. |
| `repo init [--mime RULES]` | Create a repository. Set comma-separated [MIME rules](replica-design/components.md#file-storage) at creation only. |
| `repo list` · `repo info` | List attached folders or inspect the current folder’s settings and MIME rules. |
| `repo deinit [DIR]` | [Unregister a folder](how-to/move-folder.md#just-remove-it-from-the-list) by its exact saved path. Nested registrations stay intact. Use either `DIR` or `--repo DIR`. |

## Files and sync

| Command after `muh-disk` | Effect |
| --- | --- |
| `repo status [DIR]` | Show the current commit, local checkpoint and file states. |
| `repo stage [PATH ...]` · `repo unstage PATH ...` | [Prepare changes](how-to/send-changes.md#from-your-pc) or undo staging. Omitting paths stages all changes. |
| `repo remove PATH ...` · `repo restore PATH ...` | [Remove locally](how-to/delete-a-file.md#pc) or [cancel a pending removal](how-to/recover-a-file.md). |
| `repo discard PATH ...` | Discard local edits to tracked files. |
| `repo commit` · `repo sync [PEER ...]` | Record submitted changes locally or exchange commits with named peers. Sync defaults to all authorized peers. |
| `repo resolve PEER local` · `repo resolve PEER peer` | [Resolve conflicts](how-to/conflicts.md) and sync with one device. |
| `settings archive FOLDER DAYS` · `repo archive` | Configure or run the [local archive rule](how-to/keep-recent-photos.md). |
| `repo gc` | [Reclaim unused space](how-to/free-space.md#clear-leftovers) on this device. |

## Listener

`muh-disk serve` loads all attached folders at startup, regardless of the current directory. A missing folder or registry produces a warning. Restore the folder and restart the listener to include it. Peers initiate sync.

The CLI chooses a private IPv4 address on a physical LAN adapter, preferring `192.168.x.x` and then Wi-Fi among equal candidates. It skips bridges and tunnels. Without an eligible address it warns and listens on loopback. Linux normally chooses the source address for outgoing traffic.

Use the same `--listen IP` for invitations and serving. Use `--listen 127.0.0.1` for local tests. See [connection problems](how-to/connection.md) and [device in use](how-to/automatic-sync.md#device-in-use).

## Serve in the background with systemd

Use the Linux account that paired the devices. Stop any running `muh-disk serve` with **Ctrl+C**. Run `muh-disk peer invite` and replace `192.168.1.20` below with the address before the first `:`. If your Wi-Fi address changes, update the service and [refresh the invitation](how-to/connection.md).

The example uses the [guide’s install location](how-to/files-on-multiple-devices.md). Here `%h` means your home folder. Adjust the executable path if needed. If you set a custom `XDG_STATE_HOME`, set the same absolute path with `Environment=XDG_STATE_HOME=/path/to/state` under `[Service]`.

```sh
mkdir -p ~/.config/systemd/user
cat > ~/.config/systemd/user/muh-disk.service <<'EOF'
[Unit]
Description=muh disk peer server

[Service]
ExecStart=%h/.local/bin/muh-disk --listen 192.168.1.20 serve
Restart=on-failure
RestartSec=15

[Install]
WantedBy=default.target
EOF
systemctl --user daemon-reload
systemctl --user enable --now muh-disk
systemctl --user status muh-disk
```

A fixed `--listen` address lets systemd retry if the service starts before Wi-Fi connects. With automatic selection, a server started offline can stay on loopback until restarted. For startup before login and after logout, run `loginctl enable-linger "$USER"`. Follow the logs with `journalctl --user -u muh-disk -f`.

## Transfers and logs

During `serve`, `repo accept` or `repo sync`, transfer commands reach the running process over a private local socket. Paths are relative to the receiving repository.

| Command after `muh-disk` | Effect |
| --- | --- |
| `transfer list` · `transfer watch` | Show active and failed downloads once or refresh every second. |
| `transfer cancel PATH ...` · `transfer retry PATH ...` | Control individual files or replace the paths with `--all`. Cancellation lasts for this session. |
| `log show` · `log export FILE` | Read repository events or export all retained segments. For device logs use `log show --device` or `log export --device device.zip`. |

After the process exits, `transfer retry --all` [resumes pending downloads](how-to/missing-files.md#resume-a-download) from the current commit. It leaves the commit unchanged.

Linux stores device and repository logs under `$XDG_STATE_HOME/muh-disk`, defaulting to `~/.local/state/muh-disk`. See [sharing logs](how-to/connection.md#share-logs).
