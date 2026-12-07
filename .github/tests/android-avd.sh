#!/usr/bin/env bash
set -Eeuo pipefail
source .github/tests/android-diagnostics.sh

phase="KVM permissions"
sudo chmod a+rw /dev/kvm
phase="Android SDK tools"
# setup-android selects a versioned cmdline-tools installation or the matching latest.
sdkmanager=$(command -v sdkmanager)
sdk_bin=$(dirname "$sdkmanager")
test -x "$sdk_bin/avdmanager"
image='system-images;android-30;google_apis;x86_64'
phase="Android system image installation"
"$sdkmanager" --sdk_root="$ANDROID_HOME" --install emulator platform-tools "$image"
phase="Android virtual device creation"
export ANDROID_USER_HOME="$RUNNER_TEMP/muh-android"
export ANDROID_AVD_HOME="$ANDROID_USER_HOME/avd"
mkdir -p "$ANDROID_AVD_HOME"
printf 'ANDROID_USER_HOME=%s\nANDROID_AVD_HOME=%s\n' "$ANDROID_USER_HOME" "$ANDROID_AVD_HOME" >> "$GITHUB_ENV"
"$sdk_bin/avdmanager" create avd --force --name smoke --path "$ANDROID_AVD_HOME/smoke.avd" --package "$image" --device pixel_2 <<< no
test -s "$ANDROID_AVD_HOME/smoke.avd/config.ini"
# The Java tools and emulator can choose different default AVD index directories.
printf 'avd.ini.encoding=UTF-8\npath=%s/smoke.avd\ntarget=android-30\n' "$ANDROID_AVD_HOME" > "$ANDROID_AVD_HOME/smoke.ini"
"$ANDROID_HOME/emulator/emulator" -list-avds | grep -Fx smoke
