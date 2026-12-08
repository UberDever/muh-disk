#!/usr/bin/env python3
"""Exercise a new shared folder on an unlocked test device with the APK installed."""
import importlib.util
import re
import time
import uuid
from pathlib import Path
from tempfile import TemporaryDirectory
import subprocess

spec = importlib.util.spec_from_file_location("launch", Path(__file__).with_name("test-android-launch.py"))
launch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(launch)
shell, adb = launch.shell, launch.adb


def rendered_labels(*labels):
    raw = adb("exec-out", "screencap")
    shot = launch.rendered_text(raw)
    found = {}
    for mode in ("3", "6", "11"):
        for label in labels:
            if label not in found:
                point = launch.label_position(shot, label, mode)
                if point is None and label.endswith("/"):
                    point = launch.label_position(shot, label.rstrip("/"), mode)
                if point:
                    found[label] = point
        if len(found) == len(labels):
            break
    return found


def enter(control, destination):
    # Wait for the new screen. Retry a tap only while the original control
    # is still visible. The test device can drop input while it gains focus.
    deadline = time.monotonic() + 35
    next_tap = 0
    while time.monotonic() < deadline:
        found = rendered_labels(control, destination)
        if destination in found:
            return
        if control in found and time.monotonic() >= next_tap:
            x, y = found[control]
            print(f"Tap {control} at {x},{y}; wait for {destination}", flush=True)
            shell("input", "swipe", str(x), str(y), str(x), str(y), "100")
            next_tap = time.monotonic() + 4
        time.sleep(0.3)
    raise RuntimeError(f"Could not reach {destination!r} from {control!r}")


def back_to(destination):
    shell("input", "keyevent", "KEYCODE_BACK")
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        if destination in rendered_labels(destination):
            return
    raise RuntimeError(f"Android Back did not show {destination!r}")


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
        enter("Open existing folder", "Repository folder")
        x, y = launch.wait_for("Repository folder")
        density = int(re.findall(r"\d+", shell("wm", "density"))[-1]) / 160
        shell("input", "tap", str(x), str(y + round(38 * density)))
        shell("input", "keyevent", "KEYCODE_MOVE_END")
        shell("input", "text", name)
        if "mInputShown=true" in shell("dumpsys", "input_method"):
            shell("input", "keyevent", "KEYCODE_BACK")
        enter("Use this folder", "Commit + sync")
        enter("Commit + sync", "Stage all")
        enter("Stage all", "2 staged")
        enter("Browse", "notes/")
        enter("notes/", "day.txt")
        enter("day.txt", "Unstage")
        enter("Unstage", "Unstaged")
        back_to("notes/")
        back_to("1 staged")
        launch.tap("Commit staged files + sync")
        wait_commit(folder)
        db = Path(temp, "registry.git")
        adb("pull", folder + "/.muh-disk/registry.git", str(db))
        listed = subprocess.check_output(["git", "--git-dir", str(db), "ls-tree", "-r", "--name-only", "HEAD"], text=True).splitlines()
        assert listed == ["photo.jpg"], listed
        assert shell("cat", folder + "/notes/day.txt") == "shared note"
        print("Committed only the selected blob. The unstaged note remains in shared storage.", flush=True)


if __name__ == "__main__":
    run()
