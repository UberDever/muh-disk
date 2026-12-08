#!/usr/bin/env bash
# Execute from any directory. Requires Go, C compiler, CMake and pkg-config.
set -euo pipefail
cd "$(dirname "$0")/.."
out="$PWD/build/out"
cache="$PWD/build/cache"
mkdir -p "$out" "$cache"
export GOFLAGS="${GOFLAGS:-} -buildvcs=false"
use_git_library() {
  build/libgit2.sh "$1"
  export PKG_CONFIG_LIBDIR="$cache/prefix-$1/lib/pkgconfig"
  export CGO_ENABLED=1
  pkg-config --exists libgit2
}
linux() {
  use_git_library linux-amd64
  go build -trimpath -tags netgo,osusergo -ldflags '-s -w -linkmode external -extldflags -static' \
    -o "$out/muh-disk" ./cmd/muh-disk
  if readelf -l "$out/muh-disk" | grep -q INTERP; then
    echo 'Linux CLI unexpectedly requires a dynamic loader' >&2
    exit 1
  fi
  "$out/muh-disk" --help > /dev/null
  build/notices.sh ./cmd/muh-disk > "$out/LINUX-LICENSES.txt"
  tar -C "$out" -czf "$out/muh-disk-linux-amd64.tar.gz" muh-disk LINUX-LICENSES.txt
}
test_linux() {
  use_git_library linux-amd64
  go vet ./...
  go test -timeout 4m ./...
}
android() (
  use_git_library android-arm64
  export ANDROID_NDK_ROOT="${ANDROID_NDK_ROOT:-${ANDROID_NDK_HOME:-$ANDROID_HOME/ndk/27.2.12479018}}"
  local app=cmd/muh-disk-android sdk="$ANDROID_HOME/build-tools/36.0.0" platform="$ANDROID_HOME/platforms/android-36/android.jar"
  local tmp
  tmp=$(mktemp -d)
  trap 'chmod -R u+w "$tmp" && rm -rf -- "$tmp"' EXIT
  local_id=$(sed -n 's/.*package="\([^"]*\)".*/\1/p' "$app/AndroidManifest.xml" | head -1)
  : "${local_id:?AndroidManifest.xml must declare its package}"
  # Both gogio's javac step and its Go compiler must see the same patched driver.
  local gio_src
  gio_src=$(go list -m -f '{{.Dir}}' gioui.org)
  cp -R "$gio_src" "$tmp/gio"
  chmod u+w "$tmp/gio/app/"{os_android.go,GioActivity.java} "$tmp/gio/app"
  patch --batch --fuzz=0 -s -d "$tmp/gio" -p1 < build/gio-android-lifecycle.patch
  local native_root="$PWD"
  (cd "$tmp" && GOWORK=off go work init "$native_root")
  export GOWORK="$tmp/go.work"
  go work edit -replace="gioui.org=$tmp/gio"
  gogio -buildmode archive -target android -arch arm64 -minsdk 30 -targetsdk 36 \
    -appid "$local_id" -o "$tmp/app.aar" "./$app"
  unzip -q "$tmp/app.aar" -d "$tmp/aar"
  mkdir -p "$tmp/classes" "$tmp/dex" "$tmp/apk/lib/arm64-v8a" "$tmp/apk/assets"
  local dex_jars=("$tmp/aar/classes.jar")
  shopt -s nullglob
  dex_jars+=("$tmp"/aar/libs/*.jar)
  mapfile -d '' -t java_sources < <(find "$app/java" -type f -name '*.java' -print0)
  if (( ${#java_sources[@]} )); then
    javac --release 8 -classpath "$platform:$tmp/aar/classes.jar" -d "$tmp/classes" "${java_sources[@]}"
    jar cf "$tmp/service.jar" -C "$tmp/classes" .
    dex_jars+=("$tmp/service.jar")
  fi
  "$sdk/d8" --min-api 30 --lib "$platform" --output "$tmp/dex" "${dex_jars[@]}"
  "$sdk/aapt2" compile --dir "$app/res" -o "$tmp/resources.zip"
  "$sdk/aapt2" link -I "$platform" --manifest "$app/AndroidManifest.xml" -o "$tmp/base.apk" "$tmp/resources.zip"
  cp "$tmp/dex/"*.dex "$tmp/apk/"
  cp "$tmp/aar/jni/arm64-v8a/libgio.so" "$tmp/apk/lib/arm64-v8a/"
  GOOS=android GOARCH=arm64 build/notices.sh "./$app" > "$tmp/apk/assets/LICENSES.txt"
  (cd "$tmp/apk" && zip -q -0 "$tmp/base.apk" *.dex lib/arm64-v8a/libgio.so assets/LICENSES.txt)
  "$sdk/zipalign" -f -P 16 4 "$tmp/base.apk" "$tmp/aligned.apk"
  # A local development keystore survives rebuilds. Release signing can supply a private key instead.
  if [[ -z "${MUH_NATIVE_KEYSTORE:-}" ]]; then
    umask 077
    MUH_NATIVE_KEYSTORE="$cache/developer.p12"
    export MUH_NATIVE_KEYPASS=android
    if [[ ! -f "$MUH_NATIVE_KEYSTORE" ]]; then
      keytool -genkeypair -storetype PKCS12 -keystore "$MUH_NATIVE_KEYSTORE" -storepass:env MUH_NATIVE_KEYPASS \
        -alias native -keyalg RSA -keysize 3072 -validity 10000 -dname 'CN=muh-disk development'
    fi
  fi
  : "${MUH_NATIVE_KEYPASS:?Set the keystore password for signing}"
  "$sdk/apksigner" sign --ks "$MUH_NATIVE_KEYSTORE" --ks-pass env:MUH_NATIVE_KEYPASS \
    --out "$tmp/muh-disk.apk" "$tmp/aligned.apk"
  "$sdk/apksigner" verify --verbose --print-certs "$tmp/muh-disk.apk"
  "$sdk/zipalign" -c -P 16 4 "$tmp/muh-disk.apk"
  cp "$tmp/muh-disk.apk" "$out/muh-disk.apk"
)
case "${1:-all}" in
  linux) linux ;;
  test) test_linux ;;
  android) android ;;
  all)
    linux
    test_linux
    android
    (cd "$out" && sha256sum muh-disk-linux-amd64.tar.gz muh-disk.apk > SHA256SUMS)
    ;;
  *) echo 'Usage: package.sh [all|linux|android|test]' >&2; exit 2 ;;
esac
