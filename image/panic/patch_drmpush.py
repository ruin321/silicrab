#!/usr/bin/env python3
"""Add a synchronous shadow->scanout push that works after panic.

On a drm fbdev emulation the console writes into a shadow buffer and the
pixels only reach the screen through a scheduled work. A panicked kernel has
no workqueues left, so the panic page would sit in the shadow forever. This
adds one entry point that blits the whole framebuffer in the caller's
context, and cancels any pending damage work first so the picture cannot be
drawn twice.
"""
import sys

FN = r'''
/*
 * Silicrab: push the shadow buffer to the scanout right now.
 *
 * fbdev writes (console included) only mark damage and schedule
 * helper->damage_work; after a panic no workqueue runs, so those pixels never
 * land. Callers that must see the screen -- the panic page -- use this to
 * blit the whole framebuffer from their own context instead.
 */
bool drm_fb_helper_panic_flush(struct fb_info *info)
{
	struct drm_fb_helper *helper;
	struct drm_clip_rect clip;

	if (!info || !info->fbdefio || !info->fbdefio->deferred_io ||
	    info->fbdefio->deferred_io != drm_fb_helper_deferred_io)
		return false;

	helper = info->par;
	if (!helper || !helper->funcs || !helper->funcs->fb_dirty)
		return false;

	clip.x1 = 0;
	clip.y1 = 0;
	clip.x2 = info->var.xres;
	clip.y2 = info->var.yres;

	/* no async blit may race this one onto the scanout */
	cancel_work(&helper->damage_work);

	return helper->funcs->fb_dirty(helper, &clip) == 0;
}
EXPORT_SYMBOL_GPL(drm_fb_helper_panic_flush);

'''

K = sys.argv[1]
I = sys.argv[2]
src = open(K + "/drivers/gpu/drm/drm_fb_helper.c").read()

if "drm_fb_helper_panic_flush" not in src:
    anchor = "EXPORT_SYMBOL(drm_fb_helper_deferred_io);\n"
    assert anchor in src, "deferred_io export not found"
    src = src.replace(anchor, anchor + FN, 1)
    open(K + "/drivers/gpu/drm/drm_fb_helper.c", "w").write(src)
    print("patched drm_fb_helper.c")

hdr = I + "/drm/drm_fb_helper.h"
h = open(hdr).read()
if "drm_fb_helper_panic_flush" not in h:
    anchor = "void drm_fb_helper_deferred_io(struct fb_info *info, struct list_head *pagereflist);\n"
    assert anchor in h, "deferred_io decl not found"
    h = h.replace(anchor, anchor + "\nbool drm_fb_helper_panic_flush(struct fb_info *info);\n", 1)
    open(hdr, "w").write(h)
    print("patched drm_fb_helper.h")

p = sys.argv[3] + "/silicrab_panic.c"
s = open(p).read()
if "__weak drm_fb_helper_panic_flush" not in s:
    s = s.replace("static u32 sr_px00;", """/*
 * Provided by drm_fb_helper.c when fbdev emulation is built in; false here so
 * the fbdefio fallback below still runs on plain framebuffers.
 */
bool __weak drm_fb_helper_panic_flush(struct fb_info *info)
{
	return false;
}

static u32 sr_px00;""", 1)
    open(p, "w").write(s)
    print("patched weak stub")

s = open(p).read()
old = """no_screen:
	sr_cursor_off();
	/* the fbdev emulation paints into a shadow: push it out now */
	if (info && info->fbdefio)
		fb_deferred_io_flush_all(info);"""
new = """no_screen:
	sr_cursor_off();
	/*
	 * The fbdev emulation paints into a shadow buffer. Console output only
	 * reaches the screen via a scheduled work, and a panicked kernel has no
	 * workqueues left, so ask drm for a synchronous blit first and keep the
	 * fbdefio path as the fallback for plain framebuffers.
	 */
	if (!drm_fb_helper_panic_flush(info) && info && info->fbdefio)
		fb_deferred_io_flush_all(info);"""
if old in s:
    s = s.replace(old, new, 1)
    open(p, "w").write(s)
    print("patched paint flush")
