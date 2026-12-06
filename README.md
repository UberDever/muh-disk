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

Branch and pull request builds produce debug APKs. Version tags on `master` publish a signed release APK, the Linux CLI, and checksums to [GitHub Releases](https://github.com/UberDever/muh-disk/releases).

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

Set `versionName` in `android/app/build.gradle.kts` to the release version, increment `versionCode`, and push the changes to `master`. Once its checks pass, tag that commit. For the first signed release, `master` is prepared for `0.1.1`:

```bash
git fetch origin master
git tag -a v0.1.1 origin/master -m "muh-disk v0.1.1"
git push origin refs/tags/v0.1.1
```

Actions checks that the tag is on the history of `master` and matches the APK version. It signs the APK, verifies the signing certificate against the registered fingerprint, and publishes the verified downloads.

## License

[GNU General Public License, version 3](LICENSE).
