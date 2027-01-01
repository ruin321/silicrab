#!/usr/bin/env python3
"""Keep a RAM copy of every formatted printk message (Silicrab panic report)."""
import sys

K = sys.argv[1]
p = K + "/kernel/printk/printk.c"
s = open(p).read()
if "silicrab_log_append" in s:
    print("printk.c already patched")
    raise SystemExit(0)

inc = '#include <linux/silicrab_panic.h>\n'
anchor_inc = '#include "printk_ringbuffer.h"\n'
assert anchor_inc in s, "printk.c: include anchor missing"
s = s.replace(anchor_inc, anchor_inc + inc, 1)

anchor = "\tr.info->text_len = text_len + trunc_msg_len;\n"
assert anchor in s, "printk.c: record fill anchor missing"
s = s.replace(anchor, anchor + "\tsilicrab_log_append(&r.text_buf[0], r.info->text_len);\n", 1)
open(p, "w").write(s)
print("patched printk.c")
