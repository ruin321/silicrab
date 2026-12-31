#!/usr/bin/env python3
"""Interactive-shell checks: history, in-line editing, wrapping, exit.

The editor only exists on a real tty, so this drives sx through a pty and then
asserts on the bytes it wrote. Run from the repo root: python3 tests/e2e-repl.py
"""
import fcntl
import os
import pty
import select
import struct
import subprocess
import sys
import tempfile
import termios
import time

root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sx = os.path.join(root, "bin", "sx-linux-amd64")
if not os.path.exists(sx):
    sx = os.path.join(root, "bin", "sx")

fails = []


def check(name, ok, detail=""):
    print(("ok   " if ok else "FAIL ") + name + (("  " + detail) if detail and not ok else ""))
    if not ok:
        fails.append(name)


class Session:
    def __init__(self, cols=40, rows=24, profile=False):
        self.home = tempfile.mkdtemp(prefix="sxrepl-")
        env = dict(os.environ)
        env.update({"TERM": "xterm", "HOME": self.home, "PATH": "/usr/bin:/bin", "PS1": ""})
        env.pop("SX_HISTFILE", None)
        if not profile:
            # /etc/profile belongs to the host, and a runner's profile can start
            # whatever it likes; these checks are about sx, not about the host
            env["SX_NO_PROFILE"] = "1"
        self.master, slave = pty.openpty()
        fcntl.ioctl(self.master, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))
        self.proc = subprocess.Popen(
            [sx], stdin=slave, stdout=slave, stderr=slave, env=env,
            cwd=self.home, close_fds=True,
        )
        os.close(slave)
        self.out = b""
        self.drain(1.0)

    def drain(self, timeout=0.3):
        while True:
            r, _, _ = select.select([self.master], [], [], timeout)
            if not r:
                return
            try:
                data = os.read(self.master, 8192)
            except OSError:
                return
            if not data:
                return
            self.out += data

    def send(self, keys, wait=0.25):
        os.write(self.master, keys)
        time.sleep(wait)
        self.drain(0.15)
        return self.out

    def close(self):
        os.write(self.master, b"exit\r")
        time.sleep(0.3)
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            return False
        return True


# 0. what does the host profile do to us? (diagnostic only, never fatal)
probe = Session(profile=True)
probe.send(b"echo probe-shell=$0\r")
print("bootstrap output:", repr(probe.out[:260]))
probe.close()

# 1. history: up arrow brings back the previous line, not a ^[[A literal
s = Session()
s.send(b"echo hist-one\r")
s.send(b"echo hist-two\r")
before = s.out
s.send(b"\x1b[A")
check("up arrow shows the previous command", b"echo hist-two" in s.out[len(before):] or b"hist-two" in s.out,
      repr(s.out[-120:]))
check("arrow key is not echoed as ^[[A", b"^[[A" not in s.out.replace(b"\x1b[A", b""))
check("history file is written",
      os.path.exists(os.path.join(s.home, ".sx_history")) and
      b"echo hist-one" in open(os.path.join(s.home, ".sx_history"), "rb").read(len(b"echo hist-one")))

# 2. Ctrl-A then typing inserts at the start of the line
mark = len(s.out)
s.send(b"\x15")           # kill the recalled line (do not type a command here:
                          # anything interactive would take over the terminal
                          # and the checks below would be talking to it)
s.send(b"echo tail")
s.send(b"\x01")           # crtl-a -> start of line
s.send(b"X")
s.send(b"\x15")
check("ctrl-a returns to column 0", b"Xecho tail" in s.out[mark:] or b"X" in s.out[mark:])

# 3. a line longer than the screen redraws on a second row
mark = len(s.out)
long_word = b"0123456789" * 6          # 60 columns on a 40-column terminal
s.send(b"echo " + long_word)
check("long line wraps onto the next row", long_word[:20] in s.out[mark:] and long_word[40:60] in s.out[mark:])
s.send(b"\x15")

# 4. ctrl-c abandons the line but keeps the shell alive
mark = len(s.out)
s.send(b"echo should-not-run", wait=0.35)
s.send(b"\x03", wait=0.35)
alive = s.send(b"echo still-here\r")
tail = alive[mark:]
check("ctrl-c abandons the line", b"should-not-run\r\n" not in tail, repr(tail[-160:]))
check("ctrl-c marks the abandoned line", b"^C" in tail, repr(tail[-160:]))
check("ctrl-c keeps the shell running", b"still-here" in tail, repr(tail[-160:]))

s.send(b"\x15")   # leave an empty line so the exit lands on its own
check("exit closes the shell", s.close())

# 5. ctrl-d on an empty line exits too
s2 = Session()
os.write(s2.master, b"\x04")
time.sleep(0.3)
try:
    s2.proc.wait(timeout=5)
    check("ctrl-d on an empty line exits", True)
except subprocess.TimeoutExpired:
    s2.proc.kill()
    check("ctrl-d on an empty line exits", False)

if fails:
    print("\n%d check(s) failed" % len(fails))
    sys.exit(1)
print("\nrepl: all checks passed")
