#!/usr/bin/env python3
"""Check an installed APK on an unlocked test device with adb and Tesseract."""
import csv
import io
import os
from pathlib import Path
import subprocess
import time

PACKAGE = "dev.uberdever.muhdisk.v03"
ACTIVITY = PACKAGE + "/org.gioui.GioActivity"


def adb(*args, timeout=30):
    return subprocess.check_output(["adb", *args], timeout=timeout)


def shell(*args):
    return adb("shell", *args).decode().strip()


def wait_for(label):
    deadline = time.monotonic() + 60
    while time.monotonic() < deadline:
        shot = adb("exec-out", "screencap", "-p")
        result = subprocess.run(
            ["tesseract", "stdin", "stdout", "--psm", "6", "tsv"],
            input=shot, capture_output=True, check=True, timeout=10,
        )
        lines = {}
        for word in csv.DictReader(io.StringIO(result.stdout.decode()), delimiter="\t"):
            if word["text"].strip():
                key = (word["block_num"], word["par_num"], word["line_num"])
                lines.setdefault(key, []).append(word)
        for words in lines.values():
            for i, word in enumerate(words):
                n = len(label.split())
                phrase = " ".join(w["text"] for w in words[i:i+n])
                if phrase.casefold() == label.casefold():
                    return (int(word["left"]) + int(word["width"]) // 2,
                            int(word["top"]) + int(word["height"]) // 2)
        time.sleep(1)
    Path(os.getenv("TMPDIR", "/tmp"), "muh-disk-launch.png").write_bytes(shot)
    raise RuntimeError(f"Screen did not show {label!r}")


def tap(label):
    x, y = wait_for(label)
    shell("input", "tap", str(x), str(y))


if __name__ == "__main__":
    shell("am", "force-stop", PACKAGE)
    shell("am", "start", "-W", "-n", ACTIVITY)
    wait_for("Create repository")
    pid = shell("pidof", PACKAGE)
    if not pid:
        raise RuntimeError("App stopped after launch")
    print("Repository list appeared after cold launch", flush=True)

    # Replace the Activity in the running process, as Android can on return.
    shell("am", "start", "-W", "--activity-new-task", "--activity-clear-task", "-n", ACTIVITY)
    wait_for("Create repository")
    if shell("pidof", PACKAGE) != pid:
        raise RuntimeError("Android restarted the process during the reattachment check")
    tap("Full log")
    wait_for("Collapse")
    tap("Collapse")
    wait_for("Create repository")
    print("Recreated the Activity in the same process and operated the log", flush=True)
