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
import select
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


def frame_sig(path):
    """A cheap fingerprint of a screendump: a hash of the pixels plus how much
    of the screen is not black. Used to tell 'the console is idle at a prompt'
    from 'something is still being printed'."""
    with open(path, "rb") as f:
        data = f.read()
    body = data[600:]                      # past the P6 header
    sample = body[::997]                   # every ~1KB of pixels
    lit = sum(1 for b in sample if b)
    return hash(body), lit


def wait_quiet(q, frames_dir, need=4, limit=800):
    """Screendump until the same picture repeats `need` times: that is the
    moment the machine has stopped printing and is waiting for input. A fixed
    sleep cannot do this, because the emulated CPU has no reliable speed."""
    os.makedirs(frames_dir, exist_ok=True)
    history = []
    for i in range(limit):
        # The boot screen is part of the recording, so these frames are kept
        # and the capture that follows continues the numbering.
        path = os.path.join(frames_dir, "f%05d.ppm" % i)
        q.cmd("screendump", filename=path)
        sig = frame_sig(path)
        if sig[1] == 0:
            history = []
        else:
            history.append(sig[0])
            if len(history) >= need and len(set(history[-need:])) == 1:
                return i + 1
        time.sleep(0.25)
    return limit


def record(q, frames_dir, duration, script, serial=None, stop_when=None, start_quiet=False):
    """Grab a frame every 1/FPS seconds and run the key script at its times.

    script is a list of (t, text) fired once when elapsed passes t.
    """
    os.makedirs(frames_dir, exist_ok=True)
    first = 0
    if start_quiet:
        first = wait_quiet(q, frames_dir)
        print("  prompt after %d frames" % first)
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
        path = os.path.join(frames_dir, "f%05d.ppm" % (first + n))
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
    if serial == "pty":
        # a pty lets the caller type into the guest over the serial line: the
        # PS/2 keyboard port never registers under this kernel, so the serial
        # port is the only input path that actually reaches the guest
        argv += ["-serial", "pty"]
    elif serial:
        argv += ["-serial", "file:" + serial]
    if kernel:
        argv += ["-kernel", kernel]
        if initrd:
            argv += ["-initrd", initrd]
        argv += ["-append", append]
    log = open(os.path.join(os.path.dirname(qmp_path) or ".", "qemu-%s.log" % os.path.basename(qmp_path)), "wb")
    proc = subprocess.Popen(argv, stdout=subprocess.DEVNULL, stderr=log)
    return proc


def find_pty(q, label="serial0"):
    for _ in range(60):
        try:
            for c in q.cmd("query-chardev")["return"]:
                fn = c.get("filename", "")
                if c.get("label") == label and fn.startswith("pty:"):
                    return fn[4:]
        except SystemExit:
            pass
        time.sleep(0.2)
    raise SystemExit("no serial pty")


def serial_tail(fd, timeout):
    """Read whatever the emulated machine has said so far."""
    end = time.time() + timeout
    buf = b""
    while time.time() < end:
        r, _, _ = select.select([fd], [], [], 0.5)
        if r:
            chunk = os.read(fd, 65536)
            if not chunk:
                break
            buf += chunk
            end = time.time() + timeout
    return buf


def wait_prompt(fd, needle=b"silicrab:/#", limit=300):
    deadline = time.time() + limit
    buf = b""
    while time.time() < deadline:
        r, _, _ = select.select([fd], [], [], 1.0)
        if r:
            buf += os.read(fd, 65536)
            if needle in buf:
                return True
    return False


def phase_install(a):
    """Record the guided install on the VGA screen.

    Keys travel down the serial line and the menus are drawn on /dev/tty0. Both
    halves of that matter: the serial line is the only input path that can be
    driven from outside with a usable clock, and tty0 is the screen, so what the
    video shows is the screen the installer really painted.
    """
    qmp = os.path.join(a.out, "install.qmp")
    if os.path.exists(qmp):
        os.unlink(qmp)
    proc = run_qemu(a, qmp, a.kernel, a.initrd, "console=ttyS0,115200", a.disk, "pty")
    q = QMP(qmp)
    pty = find_pty(q)
    print("  serial pty %s" % pty, flush=True)
    fd = os.open(pty, os.O_RDWR | os.O_NOCTTY)
    if not wait_prompt(fd):
        raise SystemExit("the live image never reached a prompt on the serial line")
    serial_tail(fd, 0.5)
    print("  prompt reached, starting the installer", flush=True)

    frames = os.path.join(a.out, "install")
    if os.path.isdir(frames):
        for f in os.listdir(frames):
            os.unlink(os.path.join(frames, f))
    os.makedirs(frames, exist_ok=True)

    # the installer keeps its stdin on ttyS0 (keys from here) and paints on tty0
    os.write(fd, b"silicrab-install </dev/ttyS0 >/dev/tty0 2>&1\n")

    start = time.time()
    steps = [
        (4.0, b"\r"),                     # welcome -> continue
        (6.5, b"\r"),                     # target list -> disk
        (9.0, b"\r"),                     # disk list -> first disk
        (11.5, b"\x1b[B\r"),              # cancel -> erase and install
        (14.0, b"silicon\r"),             # hostname
        (17.0, b"\r"),                    # empty root password
        (19.5, b"\x1b[B\r"),             # back -> start installing
    ]
    n = 0
    quiet = 0
    prev = None
    while True:
        elapsed = time.time() - start
        if elapsed > a.duration:
            break
        while steps and elapsed >= steps[0][0]:
            _, keys = steps.pop(0)
            os.write(fd, keys)
        path = os.path.join(frames, "f%05d.ppm" % n)
        q.cmd("screendump", filename=path)
        with open(path, "rb") as fh:
            sig = hash(fh.read()[600:][::257])
        quiet = quiet + 1 if sig == prev else 0
        prev = sig
        n += 1
        # the run ends on the finished page, which waits for a key: a screen
        # that has stopped changing after the install phase began is the end
        if elapsed > 45.0 and quiet >= 10:
            break
        time.sleep(1.0 / FPS)
    print("  install: %d frames, %.0fs" % (n, time.time() - start), flush=True)
    try:
        q.cmd("quit")
    except SystemExit:
        pass
    proc.wait(timeout=30)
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
    # The whole boot is recorded: GRUB's menu, the kernel, init, the shell. The
    # ready moment is found by watching the screen go quiet, and the commands
    # follow it.
    script = [
        (1.5, "cat /etc/hostname\n"),
        (5.0, "uname -r\n"),
        (8.5, "ls /boot\n"),
        (12.0, "scrab list --installed\n"),
    ]
    frames = os.path.join(a.out, "boot")
    n = record(q, frames, a.duration, script, start_quiet=True)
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
        a.duration = 180.0 if a.phase == "install" else 120.0
    os.makedirs(a.out, exist_ok=True)
    out = phase_install(a) if a.phase == "install" else phase_boot(a)
    print("wrote", out, os.path.getsize(out), "bytes")


if __name__ == "__main__":
    main()
