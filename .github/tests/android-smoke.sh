#!/usr/bin/env bash
set -Eeuo pipefail
source .github/tests/android-diagnostics.sh
phase="emulator boot"

emulator="$ANDROID_HOME/emulator/emulator"
"$emulator" -avd smoke -port 5554 -accel on -no-window -no-audio -no-snapshot \
    -no-boot-anim -gpu swiftshader_indirect > "$RUNNER_TEMP/emulator.log" 2>&1 &
emulator_pid=$!
export ANDROID_SERIAL=emulator-5554
cleanup() {
    if (( $? != 0 )); then
        if [[ $phase == "emulator boot" ]]; then
            annotate_error "Emulator output" "$(tail -c 1500 "$RUNNER_TEMP/emulator.log")"
        fi
        tail -80 "$RUNNER_TEMP/emulator.log"
        timeout 10 adb logcat -d -t 350 || true
        timeout 10 adb shell cat /sdcard/window.xml || true
    fi
    kill "$emulator_pid" 2>/dev/null || true
}
trap 'cleanup; cat "$android_log" >&3' EXIT

for second in {1..120}; do
    kill -0 "$emulator_pid"
    if adb get-state 2>/dev/null | grep -Fxq device; then break; fi
    sleep 1
done
timeout 15 adb wait-for-device
timeout 240 bash -c 'until [[ $(adb shell getprop sys.boot_completed | tr -d "\r") == 1 ]]; do sleep 2; done'
adb shell input keyevent KEYCODE_WAKEUP
adb shell wm dismiss-keyguard
adb shell wm size 1200x2200
adb shell wm density 240
phase="APK installation and permissions"
adb install -g dist/termux.apk
adb install dist/muh-disk.apk
phase="Termux bootstrap"
adb shell am start -W -n com.termux/.app.TermuxActivity
prefix=/data/data/com.termux/files/usr
home=/data/data/com.termux/files/home
# The bootstrap installs files under usr-staging and renames it to usr when ready.
timeout 120 bash -c 'until adb shell run-as com.termux test -x "$1/bin/bash"; do sleep 2; done' _ "$prefix"
adb shell -T "run-as com.termux sh -c 'cat > $prefix/bin/muh-disk && chmod 700 $prefix/bin/muh-disk'" < dist/muh-disk-x86_64
adb shell -T "run-as com.termux sh -c 'mkdir -p $home/.termux && echo allow-external-apps=true >> $home/.termux/termux.properties'"
adb shell am force-stop com.termux
adb shell am start -W -n com.termux/.app.TermuxActivity

phase="Android command permission and settings fallback"
adb shell am start -W -n dev.uberdever.muhdisk/.MainActivity
ui() { python3 .github/tests/android-ui.py "$@"; }
controller=$(adb shell cmd package resolve-activity --brief -a android.content.pm.action.REQUEST_PERMISSIONS | tail -1 | cut -d/ -f1 | tr -d '\r')
ui tap 'Set up Termux'
ui tap 'Grant Termux command access'
ui tap ':id/permission_deny_button' "$controller"
ui wait 'Open muh-disk settings'
ui tap 'Cancel'
ui tap 'Grant Termux command access'
ui tap ':id/permission_allow_button' "$controller"
ui wait 'Termux command access allowed.'
ui tap 'Grant shared folder access'
ui wait 'Open Termux settings'
ui tap 'Cancel'
phase="initial Termux callback"
ui tap 'Use already installed tools'
ui wait 'Repository list refreshed.'
ui tap '‹ Back'

phase="Termux Git installation and CLI transfer"
termux_env="run-as com.termux /system/bin/env HOME=$home PREFIX=$prefix TMPDIR=$prefix/tmp PATH=$prefix/bin:/system/bin LD_PRELOAD=$prefix/lib/libtermux-exec.so"
timeout 360 adb shell -T "$termux_env $prefix/bin/bash -se" <<'TERMUX'
trap 'echo "Termux command failed at line $LINENO: $BASH_COMMAND" >&2' ERR
cd "$HOME"
export DEBIAN_FRONTEND=noninteractive
apt-get -o Acquire::Retries=3 update
apt-get -o Acquire::Retries=3 -o Dpkg::Options::=--force-confold install -y git
git config --global user.name 'Emulator smoke test'
git config --global user.email android@example.invalid
a="$HOME/phone"
b="$HOME/tablet"
muh-disk setup --device phone --mime 'image/*' "$a"
muh-disk setup --device tablet "$b"
muh-disk --repo "$a" peer tablet "$b"
muh-disk --repo "$b" peer phone "$a"
echo hello > "$a/note.txt"
printf '\211PNG\r\n\032\nsmoke' > "$a/photo.png"
muh-disk --repo "$a" commit
muh-disk --repo "$a" sync
cmp "$a/note.txt" "$b/note.txt"
muh-disk --repo "$a" work
cmp "$a/photo.png" "$b/photo.png"
TERMUX
phase="create and open a repository in the Android UI"
ui tap 'New repository'
ui tap 'Create repository'
ui wait '/storage/emulated/0/Documents/muh-disk'
shared_repo=/storage/emulated/0/Documents/muh-disk
adb shell test -e "$shared_repo/.git"
# The UI asks the running Termux app to change trust in its shared-storage
# context. ADB run-as can independently read the private Git configuration.
wait_for_git_trust() {
    local expected=$1 config observed deadline=$((SECONDS + 45))
    while (( SECONDS < deadline )); do
        config=$(timeout 10 adb shell -T "$termux_env git config --global --list") || return 1
        observed=absent
        if grep -Fqx "safe.directory=$shared_repo" <<< "$config"; then observed=present; fi
        if [[ $observed == "$expected" ]]; then return 0; fi
        sleep 1
    done
    echo "Expected $shared_repo to be $expected in Termux Git safe.directory" >&2
    return 1
}
ui tap 'Repository settings'
wait_for_git_trust absent
ui tap 'Trust this folder in Termux Git'
wait_for_git_trust present
ui tap 'Remove Git trust for this folder'
wait_for_git_trust absent
ui tap '‹ Back'
ui tap 'Add peer'
ui wait 'Pair via SSH'
ui tap 'Enter a known path manually'
ui tap 'Peer name'
adb shell input text tablet
ui tap 'Local path or user@host:/path'
adb shell input text "$home/tablet"
adb shell input keyevent KEYCODE_BACK
ui tap 'Save peer'
ui wait tablet
ui tap '‹ Back'
ui tap '‹ Back'

phase="remembered repository callback"
expected=$(adb shell "$termux_env $prefix/bin/realpath $home/phone" | tr -d '\r')
test -n "$expected"
python3 .github/tests/android-ui.py tap 'Refresh repositories'
python3 .github/tests/android-ui.py wait "$expected"

phase="Android commit"
# Drive a second commit and its delivery through the Android UI itself.
adb shell -T "$termux_env $prefix/bin/bash -se" <<'TERMUX'
cd "$HOME/phone"
echo 'committed from Android' > ui-note.txt
echo 'sent from Android' > ui-shot.png
TERMUX
ui tap "$expected"
ui tap 'Review and commit changes'
ui wait 'No deletions or restorations need confirmation.'
ui tap 'Commit reviewed changes'
timeout 75 bash -c 'until adb shell run-as com.termux test -f "$1"; do sleep 1; done' _ "$home/tablet/ui-note.txt"
adb shell "$termux_env cmp $home/phone/ui-note.txt $home/tablet/ui-note.txt"
adb shell "run-as com.termux test ! -f $home/tablet/ui-shot.png"
phase="Android delivery"
ui tap '‹ Back'
ui tap 'Delivery jobs'
ui tap 'Process this repository once'
timeout 75 bash -c 'until adb shell run-as com.termux test -f "$1"; do sleep 1; done' _ "$home/tablet/ui-shot.png"
adb shell "$termux_env cmp $home/phone/ui-shot.png $home/tablet/ui-shot.png"
