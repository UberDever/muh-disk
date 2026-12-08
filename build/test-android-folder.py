#!/usr/bin/env python3
"""Exercise a new shared folder on an unlocked test device with the APK installed."""
import importlib.util
import re
import time
import uuid
import xml.etree.ElementTree as ET
from pathlib import Path
from tempfile import TemporaryDirectory
import subprocess

spec = importlib.util.spec_from_file_location("launch", Path(__file__).with_name("test-android-launch.py"))
launch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(launch)
shell, adb = launch.shell, launch.adb


def locate(text, editor=False):
    # Gio exposes the document text as accessibility labels. Some Android
    # images only expose the surface. In that case use the rendered text.
    try:
        dump = shell("uiautomator", "dump", "/data/local/tmp/muh-ui.xml")
        if "dumped" in dump.lower():
            for node in ET.fromstring(shell("cat", "/data/local/tmp/muh-ui.xml")).iter("node"):
                a = node.attrib
                labels = (a.get("text", ""), a.get("content-desc", ""))
                if (editor and a.get("class") == "android.widget.EditText") or any(label == text or label.startswith(text + " · ") for label in labels):
                    x1, y1, x2, y2 = map(int, re.findall(r"\d+", a["bounds"]))
                    return (x1 + x2) // 2, (y1 + y2) // 2
    except (RuntimeError, ET.ParseError):
        pass
    if editor:
        x, y = launch.wait_for("Repository folder")
        density = int(re.findall(r"\d+", shell("wm", "density"))[-1]) / 160
        return x, y + round(42 * density)
    return launch.wait_for(text)


def click(text, editor=False):
    print(f"Tap {text}", flush=True)
    x, y = locate(text, editor)
    shell("input", "tap", str(x), str(y))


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
        click("Open existing folder")
        click("/storage/emulated/0/", editor=True)
        shell("input", "keyevent", "KEYCODE_MOVE_END")
        shell("input", "text", name)
        if "mInputShown=true" in shell("dumpsys", "input_method"):
            shell("input", "keyevent", "KEYCODE_BACK")
        click("Use this folder")
        click("Commit + sync")
        click("Stage all")
        locate("2 staged")
        click("Browse")
        click("notes/")
        click("day.txt")
        click("Unstage")
        locate("day.txt")
        shell("input", "keyevent", "KEYCODE_BACK")
        locate("notes/")
        shell("input", "keyevent", "KEYCODE_BACK")
        locate("1 staged")
        click("Commit staged files + sync")
        wait_commit(folder)
        db = Path(temp, "registry.git")
        adb("pull", folder + "/.muh-disk/registry.git", str(db))
        listed = subprocess.check_output(["git", "--git-dir", str(db), "ls-tree", "-r", "--name-only", "HEAD"], text=True).splitlines()
        assert listed == ["photo.jpg"], listed
        assert shell("cat", folder + "/notes/day.txt") == "shared note"
        print("Committed only the selected blob. The unstaged note remains in shared storage.", flush=True)


if __name__ == "__main__":
    run()
