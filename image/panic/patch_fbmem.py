#!/usr/bin/env python3
"""Hand the panic screen the fb_info as soon as a framebuffer is registered.

fbmem.c only calls the FB_EVENT_FB_REGISTERED notifier when the obscure
Gumstix board is enabled, so a notifier client alone never learns about the
screen. Hook the one place where the fb is published instead.
"""
import sys

K = sys.argv[1]
p = K + "/drivers/video/fbdev/core/fbmem.c"
s = open(p).read()
if "silicrab_fb_register" in s:
    print("fbmem.c already patched")
    raise SystemExit(0)

inc = '#include <linux/silicrab_panic.h>\n'
anchor_inc = '#include <linux/fb.h>\n'
if anchor_inc in s:
    s = s.replace(anchor_inc, anchor_inc + inc, 1)
else:
    s = inc + s

anchor = "\tregistered_fb[i] = fb_info;\n"
assert anchor in s, "fbmem.c: registered_fb assignment not found"
s = s.replace(anchor, anchor + "\tsilicrab_fb_register(fb_info);\n", 1)
open(p, "w").write(s)
print("patched fbmem.c")
