#!/usr/bin/env python3
"""Exercise a new shared folder on an unlocked test device with the APK installed."""
import importlib.util
import struct
import time
import uuid
from pathlib import Path
from tempfile import TemporaryDirectory
import subprocess

spec = importlib.util.spec_from_file_location("launch", Path(__file__).with_name("test-android-launch.py"))
launch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(launch)
shell, adb = launch.shell, launch.adb


def rendered_buttons():
    raw = adb("exec-out", "screencap")
    width, height, fmt = struct.unpack_from("<III", raw)
    if (width, height, fmt) != (720, 1280, 1):
        raise RuntimeError("Run the folder test on a 720 × 1280 RGBA display at 240 dpi")
    pixels = memoryview(raw)[-4 * width * height:]
    # Sample the left edge of list buttons, clear of their centered labels.
    return {y for y in range(45, 960) if tuple(pixels[4*(y*width+48):4*(y*width+48)+3]) == (132, 223, 204)}


def press(y):
    shell("input", "swipe", "300", str(y), "300", str(y), "100")


def wait_screen(on, off=(), tap_y=None):
    until = time.monotonic() + 25
    next_press = 0
    while time.monotonic() < until:
        buttons = rendered_buttons()
        if all(y in buttons for y in on) and all(y not in buttons for y in off):
            return
        if tap_y is not None and tap_y in buttons and time.monotonic() >= next_press:
            print(f"Tap row at y={tap_y}", flush=True)
            press(tap_y)
            next_press = time.monotonic() + 3
        time.sleep(0.25)
    raise RuntimeError(f"Screen did not contain button rows {on}, excluding {off}")


def wait_commit(folder):
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        if shell("ls", folder + "/.muh-disk/registry.git/refs/heads"):
            return
        time.sleep(0.5)
    raise RuntimeError("The shared folder has no commit")


def run():
    name = "muhuitest" + uuid.uuid4().hex[:8]
    folder = "/storage/emulated/0/" + name
    shell("mkdir", "-p", folder + "/notes")
    with TemporaryDirectory() as temp:
        src = Path(temp, "sample")
        src.write_text("shared note")
        adb("push", str(src), folder + "/notes/day.txt")
        src.write_bytes(b"\x00\x01photo")
        adb("push", str(src), folder + "/photo.jpg")
        shell("appops", "set", launch.PACKAGE, "MANAGE_EXTERNAL_STORAGE", "allow")
        shell("am", "force-stop", launch.PACKAGE)
        shell("am", "start", "-W", "-n", launch.ACTIVITY)
        # Geometry comes from the same Gio layout driven by a local input
        # router at 240 dpi. Verify visible buttons before sending input.
        wait_screen([130, 192], [235])
        wait_screen([235], [130], tap_y=192)
        press(170)
        shell("input", "keyevent", "KEYCODE_MOVE_END")
        shell("input", "text", name)
        if "mInputShown=true" in shell("dumpsys", "input_method"):
            shell("input", "keyevent", "KEYCODE_BACK")
        wait_screen([130, 192, 254, 316], tap_y=235)
        assert shell("cat", folder + "/.muh-disk/registry.git/HEAD").startswith("ref: ")
        wait_screen([130, 192, 377], [254], tap_y=192)
        press(127)  # Stage all
        time.sleep(0.6)
        wait_screen([169, 231], [130], tap_y=189)  # Browse
        press(169)  # notes/
        time.sleep(0.4)
        press(231)  # day.txt
        wait_screen([211], [169, 251])
        press(211)  # Unstage
        wait_screen([169, 231], [198])
        shell("input", "keyevent", "KEYCODE_BACK")
        time.sleep(0.4)
        shell("input", "keyevent", "KEYCODE_BACK")
        wait_screen([130, 192, 377], [254])
        press(377)  # Commit staged files + sync
        wait_commit(folder)
        db = Path(temp, "registry.git")
        adb("pull", folder + "/.muh-disk/registry.git", str(db))
        listed = subprocess.check_output(["git", "--git-dir", str(db), "ls-tree", "-r", "--name-only", "HEAD"], text=True).splitlines()
        assert listed == ["photo.jpg"], listed
        assert shell("cat", folder + "/notes/day.txt") == "shared note"
        print("Committed only the selected blob. The unstaged note remains in shared storage.", flush=True)


if __name__ == "__main__":
    run()
