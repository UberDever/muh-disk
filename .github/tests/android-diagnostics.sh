# Capture output until exit so the failure trap can include the actual CLI error.
android_log=$(mktemp "$RUNNER_TEMP/android-step.XXXXXX")
exec 3>&1
exec >"$android_log" 2>&1
annotate_error() {
    local title=$1 message=$2
    message=${message//%/%25}
    message=${message//$'\r'/%0D}
    message=${message//$'\n'/%0A}
    printf '::error title=%s::%s\n' "$title" "$message" >&3
}
android_failure() {
    local status=$1 command=$2
    annotate_error "$phase" "Exit $status running ${command:0:300}. $(tail -c 1500 "$android_log")"
}
trap 'android_failure "$?" "$BASH_COMMAND"' ERR
trap 'cat "$android_log" >&3' EXIT
