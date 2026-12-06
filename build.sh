#!/usr/bin/env bash
# Requires the Android SDK 36, NDK, JDK, Go toolchain and gogio v0.10.3.
set -euo pipefail
cd "$(dirname "$0")"
: "${ANDROID_HOME:?}" "${ANDROID_NDK_ROOT:?}" "${PROBE_KEYSTORE:?}" "${PROBE_KEYPASS:?}"
export GOFLAGS=-buildvcs=false
tools="$ANDROID_HOME/build-tools/36.0.0"
platform="$ANDROID_HOME/platforms/android-36/android.jar"
mkdir -p build
gogio -target android -arch arm64 -minsdk 30 -targetsdk 36 -buildmode archive \
  -appid dev.uberdever.storageprobe -ldflags="-extldflags=-Wl,-z,max-page-size=16384" -o build/probe.aar .
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
unzip -q build/probe.aar -d "$tmp/aar"
mkdir -p "$tmp/dex" "$tmp/apk/lib/arm64-v8a"
"$tools/d8" --min-api 30 --lib "$platform" --output "$tmp/dex" "$tmp/aar/classes.jar"
"$tools/aapt2" link -I "$platform" --manifest AndroidManifest.xml -o "$tmp/base.apk"
mkdir -p "$tmp/apk/assets"
cp notices/libraries.txt "$tmp/apk/assets/"
cp "$tmp/dex/classes.dex" "$tmp/apk/"
cp "$tmp/aar/jni/arm64-v8a/libgio.so" "$tmp/apk/lib/arm64-v8a/"
(cd "$tmp/apk" && zip -q -0 "$tmp/base.apk" classes.dex lib/arm64-v8a/libgio.so assets/libraries.txt)
"$tools/zipalign" -f -P 16 4 "$tmp/base.apk" "$tmp/aligned.apk"
"$tools/apksigner" sign --ks "$PROBE_KEYSTORE" --ks-pass env:PROBE_KEYPASS \
  --out build/storage-probe.apk "$tmp/aligned.apk"
"$tools/zipalign" -c -P 16 4 build/storage-probe.apk
"$tools/apksigner" verify build/storage-probe.apk
