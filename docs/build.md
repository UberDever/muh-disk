# Building from source

Run the [Makefile](../Makefile) targets from the repository root on Linux x86-64. Install Go 1.27.4 or later, Make, GCC, CMake, pkg-config, curl and patch. The build downloads and checks libgit2.

| Target | Additional requirements | Output |
| --- | --- | --- |
| `make test` | — | Go tests with the race detector |
| `make linux` | binutils and musl-gcc (`musl-tools` on Debian) | `build/out/muh-disk` and `build/out/muh-disk-linux-amd64.tar.gz` |
| `make android` | JDK 21 and the Android tools below | `build/out/muh-disk.apk` for ARM64, Android 11 or later |

## Android

Install SDK platform 36, build-tools 36.0.0 and NDK 27.2.12479018. Set `ANDROID_HOME` to the SDK directory.

```sh
export ANDROID_NDK_ROOT="$ANDROID_HOME/ndk/27.2.12479018"
make android
```

The build generates a development signing key at `build/cache/android-debug.p12` on first use. Keep it for subsequent builds. Android requires a matching signature and a suitable version code to update an existing installation, including 0.3 builds.

## License notices

Both targets collect notices from their Go dependencies. After building both packages, run `python3 build/test-notices.py` to verify the packaged texts.

- **Linux** — The archive includes [LICENSE](../LICENSE), `go-notices.txt`, `libgit2-notices.txt` and `musl-notices.txt`.
- **Android** — **☰ → About → Open-source licenses** shows the notices offline. Select a component to read or copy its text.
