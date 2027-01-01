#!/usr/bin/env python3
"""Paint the panic screen right before panic() halts the machine."""
import re
import sys

K = sys.argv[1]
p = K + "/kernel/panic.c"
s = open(p).read()
if "silicrab_panic_screen" in s:
    print("panic.c already patched")
    raise SystemExit(0)

inc = '#include <linux/silicrab_panic.h>\n'
anchor_inc = '#include <linux/kmsg_dump.h>\n'
assert anchor_inc in s, "panic.c: include anchor missing"
s = s.replace(anchor_inc, anchor_inc + inc, 1)

# the tail of panic(): interrupts come back on, then it loops forever
m = re.search(r"\n\tlocal_irq_enable\(\);\n\tfor \(i = 0; ; i \+= PANIC_TIMER_STEP\) \{", s)
assert m, "panic.c: halt loop anchor missing"
s = s[:m.start()] + "\n\tsilicrab_panic_screen(buf);" + s[m.start():]
open(p, "w").write(s)
print("patched panic.c")
