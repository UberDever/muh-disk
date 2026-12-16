#!/usr/bin/env bash
set -euo pipefail

# Gio 0.10.3 waits for a new Go window even when Android reuses the old one.
# Apply the native 0.2 lifecycle fix to an isolated copy for the APK build.
root=$(pwd)
go mod download gioui.org
gio=$(go list -m -f '{{.Dir}}' gioui.org)
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp" && rm -rf -- "$tmp"' EXIT
cp -R "$gio" "$tmp/gio"
chmod u+w "$tmp/gio/app" "$tmp/gio/app/os_android.go" "$tmp/gio/app/GioActivity.java"
patch --batch --fuzz=0 -s -d "$tmp/gio" -p1 < build/gio-android-lifecycle.patch
cp cmd/android/java/*.java "$tmp/gio/app/"
(cd "$tmp" && GOWORK=off go work init "$root")
# The packager embeds the splash theme. Build it with our window colors.
tool=gioui.org/cmd@v0.10.3
go mod download "$tool"
tool_src=$(go list -m -f '{{.Dir}}' "$tool")
cp -R "$tool_src" "$tmp/cmd"
chmod u+w "$tmp/cmd/gogio" "$tmp/cmd/gogio/androidbuild.go"
patch --batch --fuzz=0 -s -d "$tmp/cmd" -p1 < build/gogio-dark-theme.patch
patch --batch --fuzz=0 -s -d "$tmp/cmd" -p1 < build/gogio-archive-job.patch
(cd "$tmp/cmd" && GOWORK=off go build -buildvcs=false -o "$tmp/gogio" ./gogio)

export GOWORK="$tmp/go.work"
go work edit -replace="gioui.org=$tmp/gio"

version=$(<VERSION)
version_code=46
"$tmp/gogio" -signkey build/cache/android-debug.p12 -signpass android \
  -target android -arch arm64 -minsdk 30 -targetsdk 35 \
  -appid dev.uberdever.muhdisk.v03 -name "muh disk" -version "$version.$version_code" -ldflags "-X main.versionName=$version" \
  -o build/out/muh-disk.apk ./cmd/android
