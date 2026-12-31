#!/usr/bin/env python3
"""Snapshot the installer's pages as the VGA console actually paints them.

Not a unit test and not a mock: a real QEMU machine boots the live image, the
keys go through the emulated PS/2 keyboard, and every picture is a screendump of
the screen. Used to check what the UI really looks like on the font it ships
with, which is the only way to catch a glyph the font does not have.
"""
import argparse
import importlib.util
import os
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("ri", os.path.join(HERE, "record-install.py"))
ri = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ri)


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--out", required=True)
    p.add_argument("--kernel", required=True)
    p.add_argument("--initrd", required=True)
    p.add_argument("--disk", required=True)
    p.add_argument("--skip", type=float, default=175.0)
    a = p.parse_args()
    os.makedirs(a.out, exist_ok=True)

    qmp = os.path.join(a.out, "snap.qmp")
    if os.path.exists(qmp):
        os.unlink(qmp)
    proc = subprocess.Popen([
        "qemu-system-x86_64", "-m", "512M", "-smp", "2",
        "-display", "vnc=127.0.0.1:37", "-vga", "std",
        "-qmp", "unix:%s,server=on,wait=off" % qmp,
        "-drive", "file=%s,format=raw,if=ide,file.locking=off" % a.disk,
        "-no-reboot", "-kernel", a.kernel, "-initrd", a.initrd,
        "-append", "console=tty0",
    ], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    q = ri.QMP(qmp)
    time.sleep(a.skip)

    def snap(name):
        q.cmd("screendump", filename=os.path.join(a.out, name + ".ppm"))
        print("  " + name, flush=True)

    ri.type_text(q, "silicrab-install")
    q.key("\r")
    time.sleep(9)
    snap("01-welcome")

    q.key("\r")                       # continue
    time.sleep(7)
    snap("02-target")

    q.key("\r")                       # disk -> disk list
    time.sleep(7)
    snap("03-disks")

    q.key("\r")                       # first disk
    time.sleep(7)
    snap("04-confirm")

    q.key("down")                      # move to "erase and install"
    time.sleep(3)
    snap("05-confirm-selected")

    q.key("\r")
    time.sleep(7)
    snap("06-settings")

    try:
        q.cmd("quit")
    except SystemExit:
        pass
    proc.wait(timeout=30)

    for f in sorted(os.listdir(a.out)):
        if f.endswith(".ppm"):
            from PIL import Image
            im = Image.open(os.path.join(a.out, f)).convert("RGB")
            im.resize((im.width * 2, im.height * 2), Image.NEAREST).save(
                os.path.join(a.out, f[:-4] + ".png"))
    print("wrote", len([f for f in os.listdir(a.out) if f.endswith(".png")]), "png", flush=True)


if __name__ == "__main__":
    main()
