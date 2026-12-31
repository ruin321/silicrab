#!/usr/bin/env python3
"""Record a real QEMU session to video.

Nothing here redraws a log: the frames come from QEMU's own VGA surface via
QMP screendump, and the keystrokes go in through QMP sendkey, so the recording
is the emulated screen and the emulated keyboard, not a re-render of serial
output.

  record-install.py install  -- boot the live image, drive the guided installer
                                 with keyboard events, record until it finishes
  record-install.py boot     -- boot the disk that was installed to, record it

Both phases write frames to <out>/<phase>/*.ppm and then call ffmpeg to make
<out>/<phase>.mp4. Frames are sampled at ~4 fps and the video is upscaled 2x
with nearest-neighbour so the 80x25 text is readable.
"""

import argparse
import json
import os
import shutil
import socket
import subprocess
import sys
import time

FPS = 4

# sendkey names for the characters the installer needs typed.
CHARMAP = {
    " ": "spc", "-": "minus", ".": "dot", "/": "slash", "=": "equal",
    ",": "comma", "\n": "ret", "\t": "tab", "_": "shift-minus",
    "up": "up", "down": "down", "left": "left", "right": "right",
    "esc": "esc", "bs": "backspace",
}


class QMP:
    def __init__(self, path, wait=15.0):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        deadline = time.time() + wait
        while True:
            try:
                self.sock.connect(path)
                break
            except (FileNotFoundError, ConnectionRefusedError):
                if time.time() > deadline:
                    raise SystemExit("qmp: no socket at %s" % path)
                time.sleep(0.05)
        self.f = self.sock.makefile("rwb")
        self._result()               # greeting
        self.cmd("qmp_capabilities")

    def _result(self):
        while True:
            line = self.f.readline()
            if not line:
                raise SystemExit("qmp: connection closed")
            msg = json.loads(line)
            if "event" in msg:
                continue
            if "error" in msg:
                raise SystemExit("qmp: %s" % msg["error"])
            return msg

    def cmd(self, name, **args):
        self.f.write((json.dumps({"execute": name, "arguments": args}) + "\n").encode())
        self.f.flush()
        return self._result()

    def key(self, ch):
        qmp_key = CHARMAP.get(ch, ch)
        self.cmd("sendkey", keys=qmp_key)


def type_text(q, text, per_key=0.055):
    """Type one character at a time; a real keyboard does not arrive at once
    and the installer reads keys in raw mode."""
    for ch in text:
        q.key(ch)
        time.sleep(per_key)


def record(q, frames_dir, duration, script):
    """Grab a frame every 1/FPS seconds and run the key script at its times.

    script is a list of (t, text) fired once when elapsed passes t.
    """
    os.makedirs(frames_dir, exist_ok=True)
    start = time.time()
    n = 0
    pending = sorted(script)
    while True:
        elapsed = time.time() - start
        if elapsed > duration:
            break
        while pending and elapsed >= pending[0][0]:
            _, text = pending.pop(0)
            type_text(q, text)
            elapsed = time.time() - start
        path = os.path.join(frames_dir, "f%05d.ppm" % n)
        q.cmd("screendump", filename=path)
        n += 1
        time.sleep(max(0.0, 1.0 / FPS))
    return n


def encode(frames_dir, out_path):
    cmd = [
        "ffmpeg", "-y", "-loglevel", "error",
        "-framerate", str(FPS), "-i", os.path.join(frames_dir, "f%05d.ppm"),
        "-vf", "scale=1440:800:flags=neighbor",
        "-pix_fmt", "yuv420p", "-c:v", "libx264", "-crf", "20",
        "-movflags", "+faststart", out_path,
    ]
    subprocess.run(cmd, check=True)
    return out_path


def run_qemu(args, qmp_path, kernel, initrd, append, disk):
    argv = [
        "qemu-system-x86_64", "-m", "512M", "-smp", "2",
        "-display", "none", "-vga", "std",
        "-qmp", "unix:%s,server=on,wait=off" % qmp_path,
        "-drive", "file=%s,format=raw,if=ide" % disk,
        "-no-reboot",
    ]
    if kernel:
        argv += ["-kernel", kernel]
        if initrd:
            argv += ["-initrd", initrd]
        argv += ["-append", append]
    proc = subprocess.Popen(argv, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
    return proc


def phase_install(a):
    qmp = os.path.join(a.out, "install.qmp")
    if os.path.exists(qmp):
        os.unlink(qmp)
    proc = run_qemu(a, qmp, a.kernel, a.initrd, "console=tty0 quiet", a.disk)
    q = QMP(qmp)
    # The live image reaches its shell about eight seconds in; the installer is
    # driven from there. Enter accepts the welcome page, the default menu entry
    # is the disk, the disk list preselects the first disk, and the two
    # confirmations start on the safe entry so they need a Down first.
    script = [
        (9.0, "silicrab-install\n"),
        (12.0, "\n"),          # welcome -> continue
        (13.5, "\n"),          # target menu -> disk
        (15.0, "\n"),          # disk list -> first disk
        (16.8, "down\n"),      # 取消 -> 擦除并安装
        (18.6, "silicon\n"),   # hostname
        (20.4, "\n"),          # empty root password
        (22.2, "down\n"),      # 返回 -> 开始安装
        (38.0, "\n"),          # done page -> power off
    ]
    frames = os.path.join(a.out, "install")
    n = record(q, frames, a.duration, script)
    try:
        q.cmd("quit")
    except SystemExit:
        pass
    proc.wait(timeout=30)
    print("install: %d frames" % n)
    return encode(frames, os.path.join(a.out, "install.mp4"))


def phase_boot(a):
    qmp = os.path.join(a.out, "boot.qmp")
    if os.path.exists(qmp):
        os.unlink(qmp)
    proc = run_qemu(a, qmp, "", "", "", a.disk)
    q = QMP(qmp)
    # GRUB picks the first entry after its timeout; the installed system's own
    # init then announces itself, and a shell shows what actually landed on the
    # disk.
    script = [
        (16.0, "\n"),
        (17.5, "cat /etc/hostname\n"),
        (20.0, "uname -r\n"),
        (22.5, "ls /boot\n"),
    ]
    frames = os.path.join(a.out, "boot")
    n = record(q, frames, a.duration, script)
    try:
        q.cmd("quit")
    except SystemExit:
        pass
    proc.wait(timeout=30)
    print("boot: %d frames" % n)
    return encode(frames, os.path.join(a.out, "boot.mp4"))


def main():
    p = argparse.ArgumentParser()
    p.add_argument("phase", choices=["install", "boot"])
    p.add_argument("--out", default="/tmp/rec")
    p.add_argument("--kernel", default="image/out/bzImage")
    p.add_argument("--initrd", default="image/out/silicrab-initramfs.cpio.gz")
    p.add_argument("--disk", required=True)
    p.add_argument("--duration", type=float, default=0.0)
    a = p.parse_args()

    if not a.duration:
        a.duration = 44.0 if a.phase == "install" else 26.0
    os.makedirs(a.out, exist_ok=True)
    out = phase_install(a) if a.phase == "install" else phase_boot(a)
    print("wrote", out, os.path.getsize(out), "bytes")


if __name__ == "__main__":
    main()
