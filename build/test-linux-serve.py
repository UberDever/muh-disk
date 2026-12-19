#!/usr/bin/env python3
"""Exercise serving and unregistering a parent repository with a live child."""
import os
from pathlib import Path
import select
import subprocess
import tempfile

cli = [Path("build/out/muh-disk").resolve(), "--listen", "127.0.0.1"]


def run(*args):
    return subprocess.check_output([*cli, *args], env=env, text=True, timeout=15).strip()


def reject_deinit(folder, reason):
    proc = subprocess.run([*cli, "repo", "deinit", folder], env=env,
                          capture_output=True, text=True, timeout=15)
    assert proc.returncode != 0 and reason in proc.stderr, proc.stderr


def snapshot(folder):
    # Include the shared Git registry in the byte comparison.
    return {p.relative_to(folder): p.read_bytes() if p.is_file() else None
            for p in folder.rglob("*")}


def check_server(missing):
    server = subprocess.Popen([*cli, "serve"], env=env, text=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    try:
        assert select.select([server.stdout], [], [], 15)[0], "serve did not start"
        assert server.stdout.readline().strip() == invitation
        reject_deinit(parent, "device in use")
        assert "no pending" in run("--repo", child, "transfer", "list").lower()
        if missing:
            assert not head.exists(), "serve recreated a missing registry"
        else:
            assert "no pending" in run("--repo", parent, "transfer", "list").lower()
    finally:
        server.terminate()
        _, log = server.communicate(timeout=15)
    assert server.returncode == 0, log
    assert ("Skipping " + str(parent) in log) == missing, log


with tempfile.TemporaryDirectory() as work:
    env = dict(os.environ, XDG_STATE_HOME=str(Path(work) / "state"))
    parent = Path(work) / "muh"
    child = parent / "personal"
    for folder in (parent, child):
        run("--repo", folder, "repo", "init")
    invitation = run("peer", "invite")
    head = parent / ".muh-disk" / "registry.git" / "HEAD"
    saved = head.read_bytes()
    head.unlink()
    check_server(missing=True)
    head.write_bytes(saved)
    check_server(missing=False)

    run("peer", "pair", "phone", "192.168.0.126:40495#" + "f" * 64)
    run("--repo", child, "repo", "share", "phone")
    (parent / "note.md").write_text("committed")
    run("--repo", parent, "repo", "stage", "note.md")
    run("--repo", parent, "repo", "commit")
    (parent / "note.md").write_text("local edits")
    (parent / "repo.json").write_text("user file")
    (child / "photo.jpg").write_bytes(b"keep")
    previous = snapshot(parent)
    run("repo", "deinit", parent)
    assert snapshot(parent) == previous
    reject_deinit(parent, "no repository registered")
    assert [line.split("\t")[1] for line in run("repo", "list").splitlines()] == [str(child)]
    assert run("peer", "invite") == invitation
    assert "phone" in run("--repo", child, "repo", "peers")

    for symlink in (False, True):
        old = Path(work) / f"old {symlink}"
        run("--repo", old, "repo", "init")
        moved = old.with_suffix(".moved")
        old.rename(moved)
        if symlink:
            old.symlink_to(child)
        previous = snapshot(moved)
        run("--repo", old, "repo", "deinit")
        assert snapshot(moved) == previous
        assert old.is_symlink() == symlink
        assert old.exists() == symlink
        assert [line.split("\t")[1] for line in run("repo", "list").splitlines()] == [str(child)]

    previous = snapshot(child)
    subprocess.run([*cli, "repo", "deinit"], cwd=child, env=env, check=True, timeout=15)
    assert snapshot(child) == previous
    assert run("repo", "list") == "No attached repositories."
