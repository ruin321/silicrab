#!/usr/bin/env python3
"""Boot the ISO and grab the graphical installer's screen from QEMU.

BIOS boot goes through GRUB, which sets the VBE mode the kernel inherits, so
this is the same path a real machine takes: no -kernel shortcut, no initramfs
hand-off. Frames come from QMP screendump, the serial log is read alongside so a
missing framebuffer is visible as text instead of a black rectangle.

  snap-gui.py --iso silicrab-live-0.1.iso --out rec/gui [--limit 420]
"""
import argparse, json, os, socket, subprocess, sys, time

def start_qemu(iso, out, mem="512M", port=33):
    qmp = os.path.join(out, "gui.qmp")
    log = os.path.join(out, "serial.log")
    if os.path.exists(qmp):
        os.unlink(qmp)
    args = ["qemu-system-x86_64", "-m", mem, "-smp", "2",
            "-cdrom", iso, "-boot", "d",
            "-display", "vnc=127.0.0.1:%d" % port, "-vga", "std",
            "-qmp", "unix:%s,server=on,wait=off" % qmp,
            "-serial", "file:" + log, "-no-reboot"]
    return subprocess.Popen(args, stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT), qmp, log

class QMP:
    def __init__(self, path, timeout=30):
        for _ in range(timeout):
            try:
                self.s = socket.socket(socket.AF_UNIX)
                self.s.connect(path)
                self.f = self.s.makefile("rwb")
                self.f.readline()
                self.cmd("qmp_capabilities")
                return
            except OSError:
                time.sleep(1)
        raise SystemExit("qmp did not come up")

    def cmd(self, name, **args):
        self.f.write((json.dumps({"execute": name, "arguments": args}) + "\n").encode())
        self.f.flush()
        while True:
            line = self.f.readline()
            if not line:
                raise SystemExit("qmp closed")
            msg = json.loads(line)
            if "return" in msg or "error" in msg:
                return msg

def lit(path):
    try:
        with open(path, "rb") as f:
            data = f.read()
    except FileNotFoundError:
        return 0.0
    body = data[600:]
    step = 997
    px = body[::step]
    return sum(1 for b in px if b) / max(1, len(px))

def colourful(path):
    """Rough test for 'a GUI is on screen': count distinct 16-bit colour buckets."""
    try:
        with open(path, "rb") as f:
            data = f.read()
    except FileNotFoundError:
        return 0
    body = data[600:]
    seen = set()
    for i in range(0, min(len(body), 1024 * 768 * 3), 97 * 3):
        seen.add((body[i] >> 4, body[i + 1] >> 4, body[i + 2] >> 4))
    return len(seen)

def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--iso", required=True)
    ap.add_argument("--out", default="rec/gui")
    ap.add_argument("--port", type=int, default=33)
    ap.add_argument("--limit", type=int, default=420)
    ap.add_argument("--every", type=float, default=4.0)
    a = ap.parse_args()
    os.makedirs(a.out, exist_ok=True)
    proc, qmp_path, log = start_qemu(a.iso, a.out, port=a.port)
    try:
        q = QMP(qmp_path)
        t0 = time.time()
        shots = []
        while time.time() - t0 < a.limit:
            p = os.path.join(a.out, "shot%03d.ppm" % len(shots))
            q.cmd("screendump", filename=p)
            l, c = lit(p), colourful(p)
            serial = ""
            if os.path.exists(log):
                with open(log, "rb") as f:
                    serial = f.read()[-4000:].decode("latin1")
            print("%5.1fs lit=%.2f colours=%d %s" % (
                time.time() - t0, l, c,
                "gui" if c > 60 and 0.03 < l < 0.9 else
                ("serial-ready" if "silicrab init" in serial else "")), flush=True)
            shots.append(p)
            if c > 60 and 0.03 < l < 0.9:
                time.sleep(1.5)
                for k in range(2):
                    q.cmd("screendump", filename=os.path.join(a.out, "gui%d.ppm" % k))
                break
            time.sleep(a.every)
        print("serial tail:")
        if os.path.exists(log):
            with open(log, "rb") as f:
                sys.stdout.write(f.read()[-1200:].decode("latin1"))
    finally:
        try:
            proc.terminate()
            proc.wait(timeout=10)
        except Exception:
            proc.kill()

if __name__ == "__main__":
    main()
