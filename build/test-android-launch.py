#!/usr/bin/env python3
"""Check an installed APK on an unlocked test device with adb and Tesseract."""
import csv
import io
import os
from pathlib import Path
import struct
import re
import xml.etree.ElementTree as ET
import subprocess
import time

PACKAGE = "dev.uberdever.muhdisk.v03"
ACTIVITY = PACKAGE + "/org.gioui.GioActivity"


def adb(*args, timeout=30):
    result = subprocess.run(["adb", *args], capture_output=True, timeout=timeout)
    if result.returncode:
        detail = (result.stdout + result.stderr).decode(errors="replace").strip()
        raise RuntimeError(f"adb {' '.join(args)} failed ({result.returncode}): {detail}")
    return result.stdout


def shell(*args):
    return adb("shell", *args).decode().strip()


def label_position(shot, label, page_mode):
    result = subprocess.run(
        ["tesseract", "stdin", "stdout", "--psm", page_mode, "tsv"],
        input=shot, capture_output=True, check=True, timeout=10,
    )
    lines = {}
    for word in csv.DictReader(io.StringIO(result.stdout.decode()), delimiter="\t"):
        if word["text"].strip():
            key = (word["block_num"], word["par_num"], word["line_num"])
            lines.setdefault(key, []).append(word)
    n = len(label.split())
    for words in lines.values():
        for i, word in enumerate(words):
            phrase = " ".join(w["text"] for w in words[i:i+n])
            if phrase.casefold() == label.casefold():
                return (int(word["left"]) + int(word["width"]) // 2,
                        int(word["top"]) + int(word["height"]) // 2)
    return None


def rendered_text(raw):
    width, height, pixel_format = struct.unpack_from("<III", raw)
    if pixel_format != 1:
        raise RuntimeError(f"Expected RGBA screenshot, got format {pixel_format}")
    pixels = memoryview(raw)[-4 * width * height:]
    # White tile captions and light text on the dark surface share a mask.
    mask = bytes(0 if min(r, g, b) > 160 else 255
                 for r, g, b in zip(pixels[::4], pixels[1::4], pixels[2::4]))
    return f"P5\n{width} {height}\n255\n".encode() + mask


def wait_for(label):
    deadline = time.monotonic() + 60
    while time.monotonic() < deadline:
        shot = rendered_text(adb("exec-out", "screencap"))
        # A filled button and a plain heading can need different segmentation.
        for mode in ("3", "6", "11"):
            point = label_position(shot, label, mode)
            if point:
                return point
        time.sleep(1)
    Path(os.getenv("TMPDIR", "/tmp"), "muh-disk-launch.png").write_bytes(adb("exec-out", "screencap", "-p"))
    raise RuntimeError(f"Screen did not show {label!r}")


def check_dark_background():
    raw = adb("exec-out", "screencap")
    width, height, pixel_format = struct.unpack_from("<III", raw)
    if pixel_format != 1:
        raise RuntimeError(f"Expected RGBA screenshot, got format {pixel_format}")
    pixels = memoryview(raw)[-4 * width * height:]
    samples = [4 * (y * width + x)
               for y in range(height // 8, 7 * height // 8, max(1, height // 40))
               for x in range(width // 8, 7 * width // 8, max(1, width // 40))]
    dark = sum(max(pixels[i:i+3]) < 80 for i in samples)
    if dark < 0.6 * len(samples):
        raise RuntimeError("The app background is light")


def tap_control(label="", class_name="", last=False):
    """Use Gio's Android accessibility nodes, including editors and duplicate labels."""
    deadline = time.monotonic() + 40
    while time.monotonic() < deadline:
        shell("uiautomator", "dump", "/data/local/tmp/muh-disk-ui.xml")
        tree = ET.fromstring(shell("cat", "/data/local/tmp/muh-disk-ui.xml"))
        matches = []
        for n in tree.iter("node"):
            if class_name and n.get("class") != class_name:
                continue
            if label and label not in (n.get("text"), n.get("content-desc")):
                continue
            x1, y1, x2, y2 = map(int, re.findall(r"-?\d+", n.get("bounds", "")))
            if x2 > x1 and y2 > y1:
                matches.append(((x1+x2)//2, (y1+y2)//2))
        if matches:
            x, y = sorted(matches, key=lambda point: point[1])[-1 if last else 0]
            shell("input", "tap", str(x), str(y))
            return
        time.sleep(0.25)
    raise RuntimeError(f"No visible {class_name} control with label {label!r}")


def tap(label):
    x, y = wait_for(label)
    shell("input", "tap", str(x), str(y))


if __name__ == "__main__":
    shell("am", "force-stop", PACKAGE)
    shell("am", "start", "-W", "-n", ACTIVITY)
    wait_for("Create repository")
    check_dark_background()
    pid = shell("pidof", PACKAGE)
    if not pid:
        raise RuntimeError("App stopped after launch")
    print("Repository list appeared after cold launch", flush=True)

    # Replace the Activity in the running process, as Android can on return.
    # Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_CLEAR_TASK.
    started = shell("am", "start", "-W", "-f", "0x10008000", "-n", ACTIVITY)
    if "Status: ok" not in started or "Activity not started" in started:
        raise RuntimeError(f"Android did not create a replacement Activity: {started}")
    wait_for("Create repository")
    if shell("pidof", PACKAGE) != pid:
        raise RuntimeError("Android restarted the process during the reattachment check")
    tap("Full log")
    wait_for("Collapse")
    check_dark_background()
    tap("Collapse")
    wait_for("Create repository")
    print("Recreated the Activity in the same process and operated the log", flush=True)
