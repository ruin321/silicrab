#!/usr/bin/env python3
"""Add fb_deferred_io_flush_all(): push a whole screen to the scanout now.

The DRM fbdev emulation draws into a shadow buffer; it only reaches the
display through deferred IO, which normally triggers on userspace page
faults. A kernel-side painter (the panic screen) never faults, so it needs
a way to say "flush every page of this framebuffer, synchronously, now".
"""
import sys

K = sys.argv[1]
p = K + "/drivers/video/fbdev/core/fb_defio.c"
s = open(p).read()
anchor = "int fb_deferred_io_init(struct fb_info *info)\n"
assert anchor in s, "fb_defio.c: init anchor missing"
add = '''/*
 * Silicrab: flush the whole framebuffer without waiting for a page fault.
 * Kernel code that paints the screen itself (the panic handler) has no
 * mapping to dirty, so it asks for everything at once, inline.
 */
void fb_deferred_io_flush_all(struct fb_info *info)
{
	struct fb_deferred_io *fbdefio;
	unsigned long off;

	if (!info || !info->fbdefio || !info->fbdefio->deferred_io)
		return;
	fbdefio = info->fbdefio;
	if (!mutex_trylock(&fbdefio->lock))
		return;

	for (off = 0; off + PAGE_SIZE <= info->fix.smem_len; off += PAGE_SIZE) {
		struct page *page = fb_deferred_io_page(info, off);

		if (!page || !fb_deferred_io_pageref_get(info, off, page))
			break;
	}
	mutex_unlock(&fbdefio->lock);

	cancel_delayed_work(&info->deferred_work);
	fb_deferred_io_work(&info->deferred_work.work);
}
EXPORT_SYMBOL_GPL(fb_deferred_io_flush_all);

'''
if "fb_deferred_io_flush_all" in s:
    print("fb_defio.c already patched")
else:
    s = s.replace(anchor, add + anchor, 1)
    open(p, "w").write(s)

h = K + "/include/linux/fb.h"
t = open(h).read()
call = "extern void fb_deferred_io_flush_all(struct fb_info *info);\n"
if call not in t:
    a = "extern int  fb_deferred_io_init(struct fb_info *info);\n"
    assert a in t, "fb.h: deferred_io_init anchor missing"
    t = t.replace(a, a + call, 1)
    open(h, "w").write(t)
print("patched fb_defio.c")
