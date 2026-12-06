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
"$sdk_bin/avdmanager" create avd --name smoke --package "$image" --device pixel_2 <<< no
