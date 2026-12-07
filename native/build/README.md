# Build the native apps

Use an x86-64 Linux host with the Go version in `native/go.mod`, GCC and static libc, CMake 3.x, Make, pkg-config, curl, patch, tar, zip and unzip. The script downloads and verifies the pinned libgit2 source and builds a static library for each target.

The Android packaging script applies the checked-in Gio 0.10.3 patch in a temporary module copy. It handles Activity reattachment, callbacks between Android views and system Back dispatch.

For Android, install JDK 21, the Android SDK platform 36, Build Tools 36.0.0, NDK 27.2.12479018 and Gio's packager. Set `ANDROID_HOME` to the SDK directory.

```sh
go install gioui.org/cmd/gogio@v0.10.3
export PATH="$(go env GOPATH)/bin:$PATH"
native/build/package.sh all
```

Use `linux`, `android`, or `test` in place of `all` for local adjustments. Installable builds go in `native/build/out/`. The Linux archive contains the standalone CLI and dependency licenses. The APK targets 64-bit ARM devices running Android 11 or later.

Local Android builds use a persistent development key in `native/build/cache/developer.p12`. Back up this key privately to continue updating the same installation. To sign with an existing key, set `MUH_NATIVE_KEYSTORE` to a keystore containing one private key and export its password in `MUH_NATIVE_KEYPASS`.

The native workflow builds both platforms in one job when tag `native-ci-1` is pushed. It also supports manual dispatch when the workflow is on the default branch. For repeatable CI signing, set the repository secrets `MUH_DISK_RELEASE_KEYSTORE_BASE64` and `MUH_DISK_RELEASE_PASSWORD`. Otherwise the runner generates a temporary development key. Android updates require the same signer as the installed APK.

To publish locally signed packages, tag the source commit `native-VERSION`. Tag its direct child `native-downloads-VERSION` with `download/muh-disk.apk`, `download/muh-disk-linux-amd64.tar.gz` and their `download/SHA256SUMS`. Push both tags and run the publish workflow on the default branch.

```sh
gh workflow run native-release.yml --ref master -f version=0.1.18 -f notes='Local file deletion is available in Android commit review.'
```

The job verifies the source and package tags and checksums, then attaches both downloads and their checksums to the GitHub prerelease. It preserves the APK signature and can resume a partial release.
