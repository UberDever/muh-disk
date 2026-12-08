#!/usr/bin/env python3
"""Check log export through DocumentsUI on the 720 × 1280 preview emulator."""
import importlib.util
import io
import json
from pathlib import Path
import re
import struct
import time
import xml.etree.ElementTree as ET
import zipfile

spec = importlib.util.spec_from_file_location("launch", Path(__file__).with_name("test-android-launch.py"))
launch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(launch)
shell, adb = launch.shell, launch.adb


def log_button(x, first_y, last_y):
    end = time.monotonic() + 30
    while time.monotonic() < end:
        raw = adb("exec-out", "screencap")
        width, height, fmt = struct.unpack_from("<III", raw)
        assert (width, height, fmt) == (720, 1280, 1)
        pixels = memoryview(raw)[-4 * width * height:]
        for y in range(first_y, last_y):
            i = 4 * (y * width + x)
            if tuple(pixels[i:i+3]) == (132, 223, 204):
                return x, y + 10
        time.sleep(0.25)
    raise RuntimeError("The log toolbar did not appear")


def press_save():
    end = time.monotonic() + 35
    while time.monotonic() < end:
        shell("uiautomator", "dump", "/data/local/tmp/export-ui.xml")
        tree = ET.fromstring(shell("cat", "/data/local/tmp/export-ui.xml"))
        for node in tree.iter("node"):
            label = node.get("text", "").casefold()
            if label in ("save", "files", "just once") or node.get("resource-id") == "android:id/button1":
                x1, y1, x2, y2 = map(int, re.findall(r"\d+", node.get("bounds")))
                shell("input", "tap", str((x1+x2)//2), str((y1+y2)//2))
                if label == "save":
                    return
                break
        time.sleep(0.3)
    raise RuntimeError("Android did not offer to save the ZIP")


def main():
    for _ in range(2):
        shell("am", "force-stop", launch.PACKAGE)
        shell("am", "start", "-W", "-n", launch.ACTIVITY)
        full = log_button(660, 850, 1190)
        time.sleep(1)
    shell("input", "tap", *map(str, full))
    export = log_button(510, 40, 260)
    shell("input", "tap", *map(str, export))
    press_save()
    end = time.monotonic() + 20
    while time.monotonic() < end:
        files = shell("find", "/sdcard/Download", "-name", "'muh-disk-logs-*.zip'").splitlines()
        for filename in files:
            try:
                with zipfile.ZipFile(io.BytesIO(adb("exec-out", "cat", filename))) as z:
                    rows = [json.loads(s) for s in z.read("current.log").splitlines()]
                    if sum("opened device logs" in r["Message"] for r in rows) >= 2:
                        print("Verified exported ZIP contains both app sessions")
                        return
            except zipfile.BadZipFile:
                pass
        time.sleep(0.5)
    raise RuntimeError("Could not verify the exported archive in Downloads")


if __name__ == "__main__":
    main()
