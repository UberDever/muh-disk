#!/usr/bin/env python3
"""Exercise a new shared folder on an unlocked test device with the APK installed."""
import importlib.util
import time
import uuid
from pathlib import Path
from tempfile import TemporaryDirectory
import subprocess

spec = importlib.util.spec_from_file_location("launch", Path(__file__).with_name("test-android-launch.py"))
launch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(launch)
shell, adb = launch.shell, launch.adb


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
        launch.tap("Create repository")
        launch.wait_for("Blob MIME types")
        launch.tap_control(class_name="android.widget.EditText")
        shell("input", "keyevent", "KEYCODE_MOVE_END")
        shell("input", "text", name)
        if "mInputShown=true" in shell("dumpsys", "input_method"):
            shell("input", "keyevent", "KEYCODE_BACK")
        launch.tap_control("Create repository", last=True)
        launch.wait_for("Transfers")
        assert shell("cat", folder + "/.muh-disk/registry.git/HEAD").startswith("ref: ")
        launch.tap("Commit")
        launch.tap("Stage all")
        launch.wait_for("Submit")
        launch.tap("Browse")
        launch.tap("notes")
        launch.tap("day.txt")
        launch.tap("Unstage")
        launch.wait_for("Parent folder")
        shell("input", "keyevent", "KEYCODE_BACK")
        launch.wait_for("notes")
        shell("input", "keyevent", "KEYCODE_BACK")
        launch.tap("Submit")
        launch.wait_for("0 selected · 1 submitted")
        launch.tap_control("Commit", last=True)
        wait_commit(folder)
        db = Path(temp, "registry.git")
        adb("pull", folder + "/.muh-disk/registry.git", str(db))
        listed = subprocess.check_output(["git", "--git-dir", str(db), "ls-tree", "-r", "--name-only", "HEAD"], text=True).splitlines()
        assert listed == ["photo.jpg"], listed
        assert shell("cat", folder + "/notes/day.txt") == "shared note"
        print("Committed only the selected blob. The unstaged note remains in shared storage.", flush=True)


if __name__ == "__main__":
    run()
