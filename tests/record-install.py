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
        # HMP's sendkey rather than the QMP command: some QEMU builds only
        # register the QMP one when a display backend hands them an input
        # handler, and the HMP path works either way.
        qmp_key = CHARMAP.get(ch, ch)
        self.cmd("human-monitor-command", **{"command-line": "sendkey " + qmp_key})


def type_text(q, text, per_key=0.055):
    """Type one character at a time; a real keyboard does not arrive at once
    and the installer reads keys in raw mode."""
    for ch in text:
        q.key(ch)
        time.sleep(per_key)


def wait_serial(path, needle, timeout):
    """Wait until the serial transcript shows a string. Writing to tty0 and
    ttyS0 at once makes this a reliable clock: the emulated CPU speed is not
    something a fixed sleep can be trusted with."""
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            with open(path, "rb") as f:
                if needle in f.read().decode("utf-8", "replace"):
                    return True
        except FileNotFoundError:
            pass
        time.sleep(0.2)
    return False


def record(q, frames_dir, duration, script, serial=None, stop_when=None):
    """Grab a frame every 1/FPS seconds and run the key script at its times.

    script is a list of (t, text) fired once when elapsed passes t.
    """
    os.makedirs(frames_dir, exist_ok=True)
    start = time.time()
    n = 0
    pending = sorted(script)
    stopped_at = None
    while True:
        elapsed = time.time() - start
        if elapsed > duration:
            break
        if stop_when and stopped_at is None and serial and serial_has(serial, stop_when):
            stopped_at = elapsed
        if stopped_at is not None and elapsed - stopped_at > 4.0:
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


def serial_has(path, needle):
    try:
        with open(path, "rb") as f:
            return needle.encode() in f.read()
    except FileNotFoundError:
        return False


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


def run_qemu(args, qmp_path, kernel, initrd, append, disk, serial):
    argv = [
        "qemu-system-x86_64", "-m", "512M", "-smp", "2",
        # A VNC backend runs headless but still registers the display and the
        # keyboard, which is what makes QMP screendump and sendkey exist at
        # all: with -display none QEMU has no input handler to send keys to.
        "-display", "vnc=127.0.0.1:%d" % (10 + os.getpid() % 40), "-vga", "std",
        "-qmp", "unix:%s,server=on,wait=off" % qmp_path,
        "-drive", "file=%s,format=raw,if=ide,file.locking=off" % disk,
        "-no-reboot",
    ]
    if serial:
        argv += ["-serial", "file:" + serial]
    if kernel:
        argv += ["-kernel", kernel]
        if initrd:
            argv += ["-initrd", initrd]
        argv += ["-append", append]
    log = open(os.path.join(os.path.dirname(qmp_path) or ".", "qemu-%s.log" % os.path.basename(qmp_path)), "wb")
    proc = subprocess.Popen(argv, stdout=subprocess.DEVNULL, stderr=log)
    return proc


def phase_install(a):
    qmp = os.path.join(a.out, "install.qmp")
    if os.path.exists(qmp):
        os.unlink(qmp)
    serial = os.path.join(a.out, "install.serial")
    if os.path.exists(serial):
        os.unlink(serial)
    proc = run_qemu(a, qmp, a.kernel, a.initrd,
                    "console=tty0 console=ttyS0,115200 quiet", a.disk, serial)
    q = QMP(qmp)
    # Any prompt style contains '/#': match the part that does not depend on
    # which sx the image was built with.
    if not wait_serial(serial, "/#", 240):
        print("install: the live image never reached a prompt", file=sys.stderr)
    # The live image reaches its shell about eight seconds in; the installer is
    # driven from there. Enter accepts the welcome page, the default menu entry
    # is the disk, the disk list preselects the first disk, and the two
    # confirmations start on the safe entry so they need a Down first.
    script = [
        (2.0, "silicrab-install\n"),
        (7.0, "\n"),           # welcome -> continue
        (9.0, "\n"),           # target menu -> disk
        (11.0, "\n"),          # disk list -> first disk
        (13.0, "down\n"),      # 取消 -> 擦除并安装
        (15.5, "silicon\n"),   # hostname
        (18.0, "\n"),          # empty root password
        (20.0, "down\n"),      # 返回 -> 开始安装
    ]
    frames = os.path.join(a.out, "install")
    n = record(q, frames, a.duration, script, serial=serial, stop_when="install finished")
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
    serial = os.path.join(a.out, "boot.serial")
    if os.path.exists(serial):
        os.unlink(serial)
    proc = run_qemu(a, qmp, "", "", "", a.disk, serial)
    q = QMP(qmp)
    # GRUB picks the first entry after its timeout; the installed system's own
    # init then announces itself, and a shell shows what actually landed on the
    # disk.
    # Boot screen from the first frame: GRUB's menu, the kernel, init, then the
    # shell. The clock here is absolute because the prompt appears at whatever
    # speed the emulated CPU manages; the commands are late enough to land after
    # it and harmless if they do not.
    script = [
        (28.0, "cat /etc/hostname\n"),
        (32.0, "uname -r\n"),
        (36.0, "ls /boot\n"),
        (40.0, "mount | head -3\n"),
    ]
    frames = os.path.join(a.out, "boot")
    n = record(q, frames, a.duration, script, serial=serial)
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
        a.duration = 60.0 if a.phase == "install" else 48.0
    os.makedirs(a.out, exist_ok=True)
    out = phase_install(a) if a.phase == "install" else phase_boot(a)
    print("wrote", out, os.path.getsize(out), "bytes")


if __name__ == "__main__":
    main()
