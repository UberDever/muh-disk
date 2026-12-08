#!/usr/bin/env bash
set -euo pipefail

# Gio 0.10.3 waits for a new Go window even when Android reuses the old one.
# Apply the native 0.2 lifecycle fix to an isolated copy for the APK build.
root=$(pwd)
gio=$(go list -m -f '{{.Dir}}' gioui.org)
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp" && rm -rf -- "$tmp"' EXIT
cp -R "$gio" "$tmp/gio"
chmod u+w "$tmp/gio/app" "$tmp/gio/app/os_android.go"
patch --batch --fuzz=0 -s -d "$tmp/gio" -p1 < build/gio-android-lifecycle.patch
(cd "$tmp" && GOWORK=off go work init "$root")
export GOWORK="$tmp/go.work"
go work edit -replace="gioui.org=$tmp/gio"

gogio -signkey build/cache/android-debug.p12 -signpass android \
  -target android -arch arm64 -minsdk 30 -targetsdk 35 \
  -appid dev.uberdever.muhdisk.v03 -name muh-disk -version 0.3.0.2 \
  -o build/out/muh-disk.apk ./cmd/android
