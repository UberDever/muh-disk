"""Tap or wait for an exact accessibility label on the running dashboard."""

import re
import subprocess
import sys
import time
import xml.etree.ElementTree as ET


def adb(*args):
    return subprocess.check_output(["adb", *args], timeout=10)


def main(action, label, package="dev.uberdever.muhdisk"):
    deadline = time.monotonic() + 60
    visible = []
    while time.monotonic() < deadline:
        try:
            adb("shell", "uiautomator", "dump", "/sdcard/window.xml")
            root = ET.fromstring(adb("exec-out", "cat", "/sdcard/window.xml"))
        except (ET.ParseError, subprocess.SubprocessError):
            time.sleep(1)
            continue
        visible = []
        for node in root.iter("node"):
            text = node.get("text")
            if text:
                visible.append(text)
            matches = (node.get("resource-id", "").endswith(label)
                       if label.startswith(":id/") else text == label)
            if matches and node.get("package") == package:
                if action == "tap":
                    left, top, right, bottom = map(int, re.findall(r"\d+", node.attrib["bounds"]))
                    adb("shell", "input", "tap", str((left + right) // 2), str((top + bottom) // 2))
                return
        time.sleep(1)
    sys.exit(f"Timed out waiting to {action} {label!r}. Visible text: {visible!r}")


if __name__ == "__main__":
    main(*sys.argv[1:])
