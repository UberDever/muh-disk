# muh-disk

A personal file storage project for Linux and Android. The Go CLI and the Kotlin/Compose app share a Go module through `gomobile bind`. The current build reads a file and displays its SHA-256 and byte size as a muh-sexpr blob pointer. The repository and transfer use cases are described in [the design](docs/design.md).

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

Each successful **Build muh-disk** Actions run provides a `muh-disk-<run number>` artifact containing the APK, a Linux x86-64 tarball and `SHA256SUMS`. Extract the artifact and run `sha256sum -c SHA256SUMS`. The tarball preserves the CLI executable bit.

Push a `v*` tag to publish the same files on GitHub Releases. Before tagging, set the Actions secret `MUH_DISK_DEBUG_KEYSTORE_BASE64` to a base64-encoded retained Android debug keystore (standard `androiddebugkey` alias and Android debug passwords). Keep a private backup. Set this secret before distributing APKs that should update in place. Branch builds can use a fresh debug key, which may require uninstalling an older build before installation.

## License

[GNU General Public License, version 3](LICENSE).
