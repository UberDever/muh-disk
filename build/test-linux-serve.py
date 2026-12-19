#!/usr/bin/env python3
"""Exercise the built CLI with a missing parent registry and a live child."""
import os
from pathlib import Path
import select
import subprocess
import tempfile

cli = [Path("build/out/muh-disk").resolve(), "--listen", "127.0.0.1"]


def run(*args):
    return subprocess.check_output([*cli, *args], env=env, text=True, timeout=15).strip()


def check_server(missing):
    server = subprocess.Popen([*cli, "serve"], env=env, text=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    try:
        assert select.select([server.stdout], [], [], 15)[0], "serve did not start"
        assert server.stdout.readline().strip() == invitation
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
