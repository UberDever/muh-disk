# Storage Probe for Android

Install the ARM64 APK on a Pixel or another ARM64 device running Android 11 or later. Open **Storage Probe → Run storage tests**. Each run uses two local mock peers and fresh sample data under **Documents/MuhDisk-Storage-Probe/run-…**. The report shows the exact directory. **Copy report** copies the visible results. Runs are retained so you can inspect or remove them with Files.

If Android denies access, tap **Set up storage access**. On GrapheneOS choose **Set up Storage Scopes** if offered and add the existing **Documents/MuhDisk-Storage-Probe** folder. When scopes are already enabled, long-press the app icon and open **App info → Storage Scopes** to edit the directory list. For full shared-storage access the manual system route is **Settings → Apps → Special app access → All files access → Storage Probe**. This is a broader permission. After reinstalling, use **Verify / recover last run** to read the old run. The default parent is Documents; **Change test location** accepts a folder relative to internal storage and appends MuhDisk-Storage-Probe. Choose the same parent again after a restart if you changed it.

## Buttons and results

- **Run storage tests** opens real file descriptors on shared storage. Two goroutines contend for one exact Git index lock. A reader checks old/new bytes during repeated atomic replacements. An editor and a receiver race to publish different content with no-replace semantics. The winner's bytes and the loser's preserved candidate are checked. The metadata flock result is reported separately. A failed operation includes the OS error.
- **Test an interrupted write → Confirm** creates a fresh run, stages a second Git index and copies half of a generated PNG. After syncing the files and a checkpoint marker, the app sends SIGKILL to its own process. Reopen it and tap **Verify / recover last run**. It checks the original commit and index, the staged index and the half-photo before completing delivery and validating the recovered data.
- **Verify / recover last run** locates the newest marked run in the selected folder and checks the Git objects, ref, index, tracked note, mock peer and job records and PNG content. To test reinstallation, finish a successful run, uninstall the app, reinstall the same APK, restore folder access and use this button. **Run storage tests** starts a fresh run.
- A clean run saves **report.txt** and verification saves **reopen.txt** in the run folder. An interrupted or failed setup may have only its partial fixture. The app does not open a production muh-disk repository.

## Scope

All application logic and UI are written in Go. Gio supplies its standard Android activity and native platform glue. The app uses the Android SDK for the primary storage path and settings intents. It requests shared-storage management and has no network permission. It requires neither Termux nor a Git executable.

The two peers are directories under one application UID. Tests use actual mount operations and two known Git-generated repository snapshots. Records are mock records; this tests filesystem behavior rather than Git transport or muh-disk interoperability. The phone compares known Git fixture bytes. The host test also runs native Git fsck. A process kill measures application interruption; surviving complete power loss requires a separate device test. Testing fresh data alone does not establish access to files created by a different Android application.

## Build and test

Run `go test -race ./engine` on Linux with Git installed. This includes restarting recovery after killing a child process. The build uses Go 1.27.4, Gio and gogio v0.10.3, Android SDK 36 with build-tools 36.0.0, NDK r27c and a JDK. Install gogio with `go install gioui.org/cmd/gogio@v0.10.3`. Set ANDROID_HOME, ANDROID_NDK_ROOT, JAVA_HOME, PROBE_KEYSTORE and PROBE_KEYPASS, put Go, gogio and the JDK on PATH, then run `./build.sh`. The output is build/storage-probe.apk.
