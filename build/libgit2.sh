#!/usr/bin/env bash
# Build the embedded Git library for one platform. All output stays under cache/.
set -euo pipefail
cd "$(dirname "$0")"
target=${1:?Usage: libgit2.sh linux-amd64|linux-amd64-musl|android-arm64}
rev=49e408b3208bc3093757a1c2db938d3590f3f412 # v1.9.7
sha=173c45822177d73bb1a97555d864ad04a3e0486eb0bc3455443a4669a35d8aa2
work="$PWD/cache/$target-$rev"
prefix="$PWD/cache/prefix-$target"
config=()
case "$target" in
  linux-amd64|linux-amd64-musl)
    [[ "$(uname -sm)" == "Linux x86_64" ]] || { echo 'Build the Linux CLI on Linux amd64.' >&2; exit 1; }
    if [[ "$target" == linux-amd64-musl ]]; then
      export CC=musl-gcc LDFLAGS=-static
    fi
    ;;
  android-arm64)
    ndk=${ANDROID_NDK_ROOT:-${ANDROID_NDK_HOME:-${ANDROID_HOME:?}/ndk/27.2.12479018}}
    config+=("-DCMAKE_TOOLCHAIN_FILE=$ndk/build/cmake/android.toolchain.cmake" -DANDROID_ABI=arm64-v8a -DANDROID_PLATFORM=android-30)
    ;;
  *) echo "Unsupported build target $target" >&2; exit 2 ;;
esac
script_hash=$(sha256sum libgit2.sh 2>/dev/null | cut -d' ' -f1)
mkdir -p "$work"
archive="$work/libgit2.tar.gz"
if [[ ! -f "$archive" ]]; then
  curl -fsSL --retry 3 "https://codeload.github.com/libgit2/libgit2/tar.gz/$rev" -o "$archive.part"
  mv "$archive.part" "$archive"
fi
echo "$sha  $archive" | sha256sum --check --status
src="$work/libgit2-$rev"
if [[ ! -f "$src/CMakeLists.txt" ]]; then tar -C "$work" -xzf "$archive"; fi
if [[ -f "$prefix/lib/libgit2.a" && -f "$prefix/lib/pkgconfig/libgit2.pc" && -f "$prefix/libgit2-notices.txt" && -f "$prefix/.build-inputs" && "$(cat "$prefix/.build-inputs")" == "$script_hash" ]]; then
  exit 0
fi
cmake -S "$src" -B "$work/obj" -DCMAKE_BUILD_TYPE=Release \
  -DCMAKE_INSTALL_PREFIX="$prefix" -DCMAKE_INSTALL_LIBDIR=lib -DCMAKE_POSITION_INDEPENDENT_CODE=ON \
  -DBUILD_SHARED_LIBS=OFF -DBUILD_TESTS=OFF -DBUILD_CLI=OFF -DUSE_SSH=OFF -DUSE_HTTPS=OFF \
  -DUSE_GSSAPI=OFF -DUSE_NTLMCLIENT=OFF -DUSE_ICONV=OFF -DREGEX_BACKEND=builtin \
  -DUSE_BUNDLED_ZLIB=ON "${config[@]}"
cmake --build "$work/obj" --parallel "${CMAKE_BUILD_PARALLEL_LEVEL:-4}"
cmake --install "$work/obj"
cat "$src/COPYING" "$src/deps/llhttp/LICENSE-MIT" "$src/deps/zlib/LICENSE" > "$prefix/libgit2-notices.txt"
printf '%s\n' "$script_hash" > "$prefix/.build-inputs"
