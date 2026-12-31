#!/usr/bin/env python3
"""Boot the ISO and grab the graphical installer's screen from QEMU.

BIOS boot goes through GRUB, which sets the VBE mode the kernel inherits, so
this is the same path a real machine takes: no -kernel shortcut, no initramfs
hand-off. Frames come from QMP screendump, the serial log is read alongside so a
missing framebuffer is visible as text instead of a black rectangle.

  snap-gui.py --iso silicrab-live-0.1.iso --out rec/gui [--limit 420]
"""
import argparse, glob, json, os, shutil, socket, struct, subprocess, sys, time, zlib

def ovmf(out):
    """Firmware pair for UEFI boot; efifb gets its framebuffer from this GOP."""
    for code in ["/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_CODE.fd",
                 "/usr/share/edk2/ovmf/OVMF_CODE.fd", "/usr/share/ovmf/OVMF.fd"]:
        if os.path.exists(code):
            vars_src = code.replace("CODE", "VARS")
            vars_dst = os.path.join(out, "OVMF_VARS.fd")
            shutil.copyfile(vars_src, vars_dst)
            return code, vars_dst
    raise SystemExit("no OVMF firmware found")

def start_qemu(iso, out, mem="512M", port=33, uefi=False):
    qmp = os.path.join(out, "gui.qmp")
    log = os.path.join(out, "serial.log")
    if os.path.exists(qmp):
        os.unlink(qmp)
    args = ["qemu-system-x86_64", "-m", mem, "-smp", "2",
            "-cdrom", iso, "-boot", "d",
            "-display", "vnc=127.0.0.1:%d" % port, "-vga", "std",
            "-qmp", "unix:%s,server=on,wait=off" % qmp,
            "-serial", "file:" + log, "-no-reboot"]
    if uefi:
        code, vars_dst = ovmf(out)
        args += ["-drive", "if=pflash,format=raw,readonly=on,file=" + code,
                 "-drive", "if=pflash,format=raw,file=" + vars_dst]
    return subprocess.Popen(args, stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT), qmp, log

def read_ppm(path):
    with open(path, "rb") as f:
        data = f.read()
    parts, off = [], 0
    while len(parts) < 4:
        while data[off:off + 1].isspace():
            off += 1
        if data[off:off + 1] == b"#":
            while data[off:off + 1] != b"\n":
                off += 1
            continue
        start = off
        while not data[off:off + 1].isspace():
            off += 1
        parts.append(data[start:off])
    off += 1
    w, h = int(parts[1]), int(parts[2])
    return w, h, data[off:off + w * h * 3]

def save_png(ppm_path, png_path):
    """Minimal PNG writer: no PIL in CI, and a screenshot is worth one."""
    w, h, rgb = read_ppm(ppm_path)
    raw = b"".join(b"\x00" + rgb[y * w * 3:(y + 1) * w * 3] for y in range(h))
    def chunk(tag, payload):
        return (struct.pack(">I", len(payload)) + tag + payload +
                struct.pack(">I", zlib.crc32(tag + payload) & 0xffffffff))
    out = b"\x89PNG\r\n\x1a\n"
    out += chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
    out += chunk(b"IDAT", zlib.compress(raw, 6))
    out += chunk(b"IEND", b"")
    with open(png_path, "wb") as f:
        f.write(out)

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
    ap.add_argument("--uefi", action="store_true", help="boot through OVMF instead of SeaBIOS")
    a = ap.parse_args()
    os.makedirs(a.out, exist_ok=True)
    proc, qmp_path, log = start_qemu(a.iso, a.out, port=a.port, uefi=a.uefi)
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
            # The installer paints a dark theme: a picture can be "few colours"
            # and still be the GUI, so the serial log gets a vote too.
            # init's own log may never reach the serial file once /dev is a real
            # devtmpfs, so the picture has to speak for itself: the installer's
            # dark theme is a lot of colours over an almost fully covered screen,
            # and "almost fully covered" is not a failure.
            launcher = "starting the graphical installer" in serial or (c > 60 and l > 0.5)
            print("%5.1fs lit=%.2f colours=%d %s" % (
                time.time() - t0, l, c,
                "gui" if launcher else
                ("serial-ready" if "silicrab init" in serial else "")), flush=True)
            shots.append(p)
            if launcher:
                time.sleep(1.5)
                for k in range(3):
                    shot = os.path.join(a.out, "gui%d.ppm" % k)
                    q.cmd("screendump", filename=shot)
                    save_png(shot, os.path.join(a.out, "gui%d.png" % k))
                    time.sleep(0.6)
                print("  wrote gui0..2.png")
                # Two more screens: Enter on Welcome goes to Target, Enter on
                # Target to Disk. Stopping there keeps the installer away from
                # anything that erases a disk.
                for idx in (1, 2):
                    q.cmd("send-key", keys=[{"type": "qcode", "data": "ret"}])
                    time.sleep(1.5)
                    pp = os.path.join(a.out, "page%d.ppm" % idx)
                    q.cmd("screendump", filename=pp)
                    save_png(pp, os.path.join(a.out, "page%d.png" % idx))
                    print("  wrote page%d.png" % idx)
                break
            time.sleep(a.every)
        # Whatever happened, the last frame is worth keeping as a PNG.
        if shots:
            save_png(shots[-1], os.path.join(a.out, "last.png"))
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
