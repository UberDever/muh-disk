"""Verify one natural Android exact alarm window on two disposable, rooted AVDs."""

import concurrent.futures
import datetime
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile
import time

PACKAGE = "dev.uberdever.muhdisk.v03"
PRIVATE = f"/data/user/0/{PACKAGE}/files"
DEVICES = {"sender": "emulator-5554", "receiver": "emulator-5556"}


def adb(role, *args, timeout=60, check=True):
    return subprocess.run(
        ["adb", "-s", DEVICES[role], *args], check=check, timeout=timeout,
        text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
    ).stdout.strip()


def shell(role, command, **options):
    return adb(role, "shell", command, **options)


def wait_until(operation, seconds, description):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = operation()
        if result:
            return result
        time.sleep(3)
    raise RuntimeError(f"Timed out waiting for {description}")


def configure(role, apk):
    adb(role, "wait-for-device", timeout=300)
    wait_until(lambda: shell(role, "getprop sys.boot_completed") == "1", 300, f"{role} boot")
    adb(role, "root")
    adb(role, "wait-for-device")
    adb(role, "install", "-r", str(apk))
    # Start and close the activity during setup to clear Android's stopped-package state.
    shell(role, f"am start -W -n {PACKAGE}/org.gioui.GioActivity")
    shell(role, "input keyevent KEYCODE_BACK")
    shell(role, f"am kill {PACKAGE}")
    shell(role, f"cmd appops set --uid {PACKAGE} MANAGE_EXTERNAL_STORAGE allow")
    shell(role, f"cmd appops set --uid {PACKAGE} RUN_ANY_IN_BACKGROUND allow")
    shell(role, f"cmd appops set {PACKAGE} SCHEDULE_EXACT_ALARM allow")
    shell(role, f"cmd deviceidle whitelist +{PACKAGE}")
    shell(role, "settings put global stay_on_while_plugged_in 0; svc wifi enable")
    def wifi_ip():
        state = shell(role, "ip -4 addr show wlan0")
        match = re.search(r"inet ([0-9.]+)/", state)
        return match and match[1]
    return wait_until(wifi_ip, 90, f"{role} Wi-Fi")


def check_lan(ips):
    with concurrent.futures.ThreadPoolExecutor(1) as pool:
        for sender, receiver in [("sender", "receiver"), ("receiver", "sender")]:
            listener = pool.submit(shell, receiver, "timeout 15 nc -l -p 28957")
            time.sleep(1)
            shell(sender, f"echo witness-{sender} | timeout 10 nc -w 2 {ips[receiver]} 28957", check=False)
            if listener.result() != f"witness-{sender}":
                raise RuntimeError(f"Wi-Fi preflight failed from {sender} to {receiver}")


def events(role):
    output = shell(role, f"cat {PRIVATE}/logs/scoped/*/current.log", check=False)
    return [json.loads(line) for line in output.splitlines() if line.startswith("{")]


def battery_policy(journal):
    prefix = "Job start conditions · "
    for event in reversed(journal):
        message = event["Message"]
        if message.startswith(prefix):
            return json.loads(message[len(prefix):])
    return {}


def asleep(role):
    power = shell(role, "dumpsys power")
    match = re.search(r"mWakefulness=(\w+)", power)
    if not match or match[1] not in ("Dozing", "Asleep"):
        raise RuntimeError(f"{role} wakefulness is {match and match[1]}")
    return match[1]


def install_fixture(role, temp, apk):
    path = temp / role
    volume = "/storage/emulated/0"
    folder = path / "folders" / role
    adb(role, "push", str(folder), f"{volume}/")
    # adb push copies files. Preserve empty Git directories on an unborn branch.
    empty = [
        shlex.quote(f"{volume}/{role}/{Path(parent).relative_to(folder)}")
        for parent, directories, files in os.walk(folder)
        if not directories and not files
    ]
    if empty:
        shell(role, "mkdir -p " + " ".join(empty))
    shell(role, f"cd {volume}/{role}/.muh-disk/registry.git && test -r HEAD && test -d objects/pack && test -d refs/heads")
    shell(role, f"mkdir -p {PRIVATE}/repositories")
    adb(role, "push", str(path / "repositories"), f"{PRIVATE}/")
    shell(role, f"chown -R $(stat -c %u /data/user/0/{PACKAGE}):$(stat -c %g /data/user/0/{PACKAGE}) {PRIVATE}; restorecon -RF {PRIVATE}")
    if role == "receiver":
        shell(role, f"cd {volume}/{role} && test ! -e note.txt && test ! -e photo.jpg")
    shell(role, "dumpsys battery unplug; input keyevent KEYCODE_SLEEP")
    shell(role, "logcat -b events -c")
    # MY_PACKAGE_REPLACED restores the saved future slot through the production path.
    adb(role, "install", "-r", str(apk))


def inspect(role):
    folder = f"/storage/emulated/0/{role}"
    raw = shell(role, f"""
        cd {folder} || exit 1
        sha256sum note.txt photo.jpg 2>/dev/null
        cd .muh-disk/registry.git || exit 1
        head=$(cat HEAD) || exit 1
        echo "$head"
        case "$head" in
            "ref: refs/heads/"*) cat "${{head#ref: }}" ;;
        esac
        cat refs/muh-disk/complete
    """, check=False)
    hashes = dict((path, digest) for digest, path in re.findall(r"^([0-9a-f]{64})\s+(note.txt|photo.jpg)$", raw, re.MULTILINE))
    refs = re.findall(r"^([0-9a-f]{40})$", raw, re.MULTILINE)
    branch = re.search(r"^ref: (refs/heads/[^\s]+)$", raw, re.MULTILINE)
    return {"hashes": hashes, "refs": refs, "head_ref": branch and branch[1], "power": asleep(role)}


def run(apk, report):
    with tempfile.TemporaryDirectory() as work, concurrent.futures.ThreadPoolExecutor(2) as pool:
        temp = Path(work)
        ips = dict(zip(DEVICES, pool.map(lambda r: configure(r, apk), DEVICES)))
        if len(set(ips.values())) != 2:
            raise RuntimeError(f"Expected distinct Wi-Fi addresses: {ips}")
        print(f"Wi-Fi addresses {ips}", flush=True)
        check_lan(ips)
        clocks = [int(shell(role, "date +%s")) for role in DEVICES]
        if max(clocks + [int(time.time())]) - min(clocks + [int(time.time())]) > 10:
            raise RuntimeError(f"Guest UTC clocks disagree with runner: {clocks}")
        due = (max(clocks) // 60 + 4) * 60
        slot = datetime.datetime.fromtimestamp(due, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        successor = datetime.datetime.fromtimestamp(due + 3600, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        expected = json.loads(subprocess.check_output(
            ["go", "run", "./build/sleeping-peers/fixture.go", work, ips["sender"], ips["receiver"], str(due)], text=True,
        ))
        print(f"Slot {slot}; expected {expected}", flush=True)
        list(pool.map(lambda r: install_fixture(r, temp, apk), DEVICES))
        for role in DEVICES:
            wait_until(lambda: any(slot in e["Message"] and "scheduler" in e["Message"] for e in events(role)), max(0, due - time.time() - 30), f"{role} to schedule {slot}")
            shell(role, f"am kill {PACKAGE}")
            wait_until(lambda: not shell(role, f"pidof {PACKAGE}", check=False), 15, f"{role} process to close")
            whitelist = shell(role, "cmd deviceidle whitelist")
            if not any(f",{PACKAGE}," in line for line in whitelist.splitlines()):
                raise RuntimeError(f"{role} lacks the battery exemption")
            policy = battery_policy(events(role))
            if policy.get("Exact alarms") is not True:
                raise RuntimeError(f"{role} lacks exact alarms: {policy}")
            if policy.get("Battery optimization") != "Exempt" or policy.get("Background restricted") is not False:
                raise RuntimeError(f"{role} Android battery policy: {policy}")
            print(f"{role} process absent, battery unrestricted, wakefulness {asleep(role)}", flush=True)
        if time.time() >= due:
            raise RuntimeError("The scheduled slot began before both peers were asleep")
        time.sleep(max(0, due - time.time()))
        while time.time() < due + 16 * 60:
            states = dict(zip(DEVICES, pool.map(inspect, DEVICES)))
            print(json.dumps(states), flush=True)
            arrived = all(
                state["hashes"] == {"note.txt": expected["note"], "photo.jpg": expected["blob"]}
                and state["head_ref"] and state["refs"] == [expected["head"], expected["head"]]
                for state in states.values()
            )
            if arrived and all(
                any(f"Android sync job started · due {slot}" in e["Message"] for e in events(role))
                for role in DEVICES
            ):
                for role in DEVICES:
                    journal = events(role)
                    wake = battery_policy(journal).get("Last alarm sync", "")
                    if f"Started · due {slot}" not in wake:
                        raise RuntimeError(f"{role} did not start the foreground service for {slot}: {wake}")
                    if not any(f"Android sync scheduler · requested {successor}" == e["Message"] for e in journal):
                        raise RuntimeError(f"{role} missing next UTC slot {successor}")
                    states[role]["alarm"] = wake
                    states[role]["next"] = successor
                    lifecycle = shell(role, "logcat -b events -d -s wm_create_activity:I wm_resume_activity:I wm_on_create_called:I wm_on_resume_called:I")
                    if PACKAGE in lifecycle:
                        raise RuntimeError(f"{role} activity opened during delivery")
                proof = {"commit": os.environ.get("TEST_REVISION"), "slot": slot, "expected": expected, "devices": states}
                (report / "result.json").write_text(json.dumps(proof, indent=2) + "\n")
                return
            time.sleep(15)
        raise RuntimeError("The shared window expired before both peers could be verified")


if __name__ == "__main__":
    apk_path, report_dir = map(Path, sys.argv[1:])
    report_dir.mkdir(parents=True, exist_ok=True)
    try:
        run(apk_path.resolve(), report_dir)
    finally:
        for role in DEVICES:
            for filename, command in [
                ("journal", f"cat {PRIVATE}/logs/scoped/*/current.log"),
                ("jobs", f"dumpsys jobscheduler {PACKAGE}"),
                ("wifi", "cmd wifi status"),
                ("alarms", f"dumpsys alarm | grep {PACKAGE}"),
                ("service", f"dumpsys activity services {PACKAGE}"),
                ("errors", "logcat -d -s muh-disk AndroidRuntime"),
                ("activity", "logcat -b events -d -s wm_create_activity:I wm_resume_activity:I"),
            ]:
                try:
                    output = shell(role, command, timeout=10, check=False)
                    (report_dir / f"{role}-{filename}.txt").write_text(output + "\n")
                except subprocess.TimeoutExpired:
                    pass
