#!/usr/bin/env python3
"""Check the packaged notices after make android linux, without a device."""
from pathlib import Path
import subprocess
import tarfile
import zipfile


def module(name):
    return Path(subprocess.check_output(
        ["go", "list", "-m", "-f", "{{.Dir}}", name], text=True).strip())


def check_text(binary, path):
    text = Path(path).read_bytes()
    if not text or text not in binary:
        raise SystemExit(f"Missing notice from {path}")


with zipfile.ZipFile("build/out/muh-disk.apk") as apk:
    app = apk.read("lib/arm64-v8a/libgio.so")
    check_text(app, "LICENSE")
    check_text(app, "build/cache/prefix-android-arm64/libgit2-notices.txt")
    check_text(app, module("golang.org/x/exp/shiny") / "materialdesign/icons/LICENSE")
    check_text(app, module("golang.org/x/image") / "font/gofont/ttfs/README")
    check_text(app, module("github.com/go-text/typesetting") / "harfbuzz/LICENSE")

with tarfile.open("build/out/muh-disk-linux-amd64.tar.gz") as archive:
    for source in ("LICENSE", "build/musl-notices.txt",
                   "build/cache/prefix-linux-amd64-musl/libgit2-notices.txt"):
        check_text(archive.extractfile(Path(source).name).read(), source)
    cli = archive.extractfile("go-notices.txt").read()

# Verify the pinned module's attribution separately from muh disk's GPLv3.
sexpr = "github.com/UberDever/muh-sexpr"
version = subprocess.check_output(
    ["go", "list", "-m", "-f", "{{.Version}}", sexpr], text=True).strip()
license_text = (module(sexpr) / "LICENSE").read_bytes()
if not license_text.startswith(b"MIT License\n"):
    raise SystemExit("Expected the MIT-licensed muh-sexpr revision")
notice = f"{sexpr} {version}\n\n".encode() + license_text
for binary in (app, cli):
    if notice not in binary:
        raise SystemExit("Missing muh-sexpr attribution or license text")
    check_text(binary, module("github.com/ipfs/go-cid") / "LICENSE")
    check_text(binary, module("github.com/yuin/goldmark") / "LICENSE")
    check_text(binary, module("golang.org/x/sys") / "LICENSE")
