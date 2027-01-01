// SPDX-License-Identifier: GPL-2.0
/*
 * Silicrab Linux panic screen.
 *
 * When the kernel panics the machine used to leave the last console lines
 * on screen and halt, which tells a user nothing and gives a developer no
 * way to ask what happened. This paints the whole panel blue, says the
 * panic in plain words, and puts a big QR code under it that carries the
 * report itself: the panic reason, the machine's version and uptime, and
 * the tail of the kernel log kept in the ring buffer below.
 *
 * Everything here has to work after the kernel has already given up: no
 * allocation, no sleeping, no locks that could be held by a dead CPU. The
 * framing also assumes single CPU progress (panic() stops the others), so
 * the ring buffer is written without locking.
 *
 * "dump": the report is not a file. A live medium runs out of RAM and the
 * kernel cannot write a filesystem after panic, so the QR *is* the dump.
 */

#include <linux/fb.h>
#include <linux/init.h>
#include <linux/jiffies.h>
#include <linux/timekeeping.h>
#include <linux/kernel.h>
#include <linux/notifier.h>
#include <linux/printk.h>
#include <linux/proc_fs.h>
#include <linux/uaccess.h>
#include <linux/smp.h>
#include <linux/string.h>
#include <linux/types.h>
#include <linux/uts.h>
#include <linux/utsname.h>
#include <linux/vt.h>
#include <linux/vt_kern.h>

#include "panicfont.h"
#include "qrcodegen.h"
#include <linux/silicrab_panic.h>

/*
 * The reason is written once and then kept. A second paint (the proc hook, a
 * repeated panic notice) must never replace a real reason with a blank one,
 * otherwise the QR report loses the only thing it exists to carry.
 */
static char sr_reason[192];
static bool sr_reason_set;

static const char *sr_remember_reason(const char *reason)
{
	if (!sr_reason_set && reason && *reason) {
		strscpy(sr_reason, reason, sizeof(sr_reason));
		sr_reason_set = true;
	}

	return sr_reason_set ? sr_reason : "(no reason given)";
}

/*
 * Stop the console from owning the panel. fbcon keeps blinking its software
 * cursor through a delayed work, which lands a black block back on the blue
 * page after we are done. vc_deccm is what fbcon_cursor() checks first, so
 * clearing it turns every later cursor draw (and its reschedule) into a no-op.
 */
static void sr_cursor_off(void)
{
#ifdef CONFIG_VT
	if (fg_console >= 0 && fg_console < MAX_NR_CONSOLES) {
		struct vc_data *vc = vc_cons[fg_console].d;

		if (vc)
			vc->vc_deccm = 0;
	}
#endif
}

/* How much kernel log is kept for the report. Bigger here costs RAM only. */
#define SR_LOG_BYTES	16384
/* The QR has a hard ceiling (version 40, ECC low, byte mode = 2953 bytes). */
#define SR_REPORT_BYTES	2900

static char sr_log[SR_LOG_BYTES];
static unsigned int sr_log_head;
static unsigned long long sr_log_total;
static struct fb_info *sr_fb;

/* 0x05 is FB_EVENT_FB_REGISTERED; upstream only names it for one obscure
 * board, so use the value the fb core actually sends.
 */
#define SR_FB_REGISTERED	0x05

/*
 * Called from vprintk_store() for every formatted message. Runs with the
 * console/printk locks held, so it may only touch its own statics.
 */
void silicrab_log_append(const char *text, size_t len)
{
	size_t i;

	if (!text || !len)
		return;
	if (len > SR_LOG_BYTES) {
		text += len - SR_LOG_BYTES;
		len = SR_LOG_BYTES;
	}
	for (i = 0; i < len; i++) {
		sr_log[sr_log_head] = text[i];
		sr_log_head = (sr_log_head + 1) % SR_LOG_BYTES;
	}
	/* printk keeps the newline in a flag, not in the text: restore the
	 * line break or the tail reads as one long run-on line.
	 */
	if (text[len - 1] != '\n') {
		sr_log[sr_log_head] = '\n';
		sr_log_head = (sr_log_head + 1) % SR_LOG_BYTES;
		len++;
	}
	sr_log_total += len;
}

static size_t sr_log_copy(char *dst, size_t want)
{
	size_t have = sr_log_total < SR_LOG_BYTES ? (size_t)sr_log_total : SR_LOG_BYTES;
	size_t start = (sr_log_head + SR_LOG_BYTES - have) % SR_LOG_BYTES;
	size_t i;

	if (want > have)
		want = have;
	for (i = 0; i < want; i++) {
		char c = sr_log[(start + have - want + i) % SR_LOG_BYTES];
		/* keep the code text-only: byte mode QR is fine with UTF-8 */
		if (c == '\n' || c == '\t')
			dst[i] = c;
		else if ((unsigned char)c < 0x20 || c == 0x7f)
			dst[i] = ' ';
		else
			dst[i] = c;
	}
	return want;
}

void silicrab_fb_register(struct fb_info *info)
{
	if (info && info->var.bits_per_pixel)
		sr_fb = info;
}

static int sr_fb_event(struct notifier_block *nb, unsigned long action, void *data)
{
	struct fb_event *ev = data;

	if (action == SR_FB_REGISTERED && ev && ev->info &&
	    ev->info->screen_base && ev->info->var.bits_per_pixel)
		sr_fb = ev->info;
	return NOTIFY_DONE;
}

static struct notifier_block sr_fb_nb = {
	.notifier_call = sr_fb_event,
};

/*
 * Painting on demand, so the screen can be looked at without crashing the
 * machine: echoing a reason into /proc/silicrab-paint renders exactly what a
 * panic would, using the live log ring and the live framebuffer. It only
 * draws pixels; nothing else is touched.
 */
/*
 * Provided by drm_fb_helper.c when fbdev emulation is built in; false here so
 * the fbdefio fallback below still runs on plain framebuffers.
 */
bool __weak drm_fb_helper_panic_flush(struct fb_info *info)
{
	return false;
}

static u32 sr_px00;
static unsigned long sr_push_drm, sr_push_fb;	/* read back after a paint, to prove the writes landed */

static ssize_t sr_paint_write(struct file *f, const char __user *ubuf,
			      size_t n, loff_t *off)
{
	char reason[160];
	size_t len = n;

	if (len >= sizeof(reason))
		len = sizeof(reason) - 1;
	if (copy_from_user(reason, ubuf, len))
		return -EFAULT;
	reason[len] = '\0';
	while (len && (reason[len - 1] == '\n' || reason[len - 1] == '\r'))
		reason[--len] = '\0';
	pr_info("silicrab: painting the panic screen (%s)\n",
		sr_remember_reason(len ? reason : NULL));
	silicrab_panic_screen(len ? reason : NULL);
	if (sr_fb) {
		const u8 *base = sr_fb->screen_base ? (const u8 *)sr_fb->screen_base
						    : (const u8 *)sr_fb->screen_buffer;
		if (base && sr_fb->var.bits_per_pixel == 32)
			sr_px00 = *(const volatile u32 *)base;
	}
	return n;
}

static ssize_t sr_paint_read(struct file *f, char __user *ubuf,
			     size_t n, loff_t *off)
{
	char out[256];
	int len;

	len = scnprintf(out, sizeof(out),
			"fb=%s node=%d id=%s geometry=%ux%u bpp=%u stride=%u base=%s "
			"log=%llu bytes px00=%08x push=drm:%lu fbdefio:%lu\n",
			sr_fb ? "found" : "none",
			sr_fb ? sr_fb->node : -1,
			sr_fb ? sr_fb->fix.id : "-",
			sr_fb ? sr_fb->var.xres : 0, sr_fb ? sr_fb->var.yres : 0,
			sr_fb ? sr_fb->var.bits_per_pixel : 0,
			sr_fb ? sr_fb->fix.line_length : 0,
			sr_fb ? (sr_fb->screen_base ? "screen_base" : "screen_buffer") : "-",
			sr_log_total, sr_px00, sr_push_drm, sr_push_fb);
	return simple_read_from_buffer(ubuf, n, off, out, len);
}

static const struct proc_ops sr_paint_ops = {
	.proc_write = sr_paint_write,
	.proc_read = sr_paint_read,
};

static int __init silicrab_panic_init(void)
{
	fb_register_client(&sr_fb_nb);
	proc_create("silicrab-paint", 0200, NULL, &sr_paint_ops);
	pr_info("silicrab: panic screen armed (paint test: /proc/silicrab-paint)\n");
	return 0;
}
late_initcall(silicrab_panic_init);

/* ---- a few pixels, written straight into the framebuffer ------------ */

struct sr_screen {
	const u8 *base;
	u32 stride;
	u32 w, h;
	u16 bpp;
	u8 ro, go, bo;
	u8 rl, gl, bl;
};

static void sr_px(struct sr_screen *s, int x, int y, u32 rgb)
{
	u8 *p;
	u32 r = (rgb >> 16) & 0xff, g = (rgb >> 8) & 0xff, b = rgb & 0xff;

	if (x < 0 || y < 0 || (u32)x >= s->w || (u32)y >= s->h)
		return;
	p = (u8 *)s->base + (u32)y * s->stride + ((u32)x * s->bpp) / 8;
	switch (s->bpp) {
	case 32:
		*(volatile u32 *)p = (r >> (8 - s->rl) << s->ro) |
				     (g >> (8 - s->gl) << s->go) |
				     (b >> (8 - s->bl) << s->bo);
		break;
	case 24:
		p[0] = b;
		p[1] = g;
		p[2] = r;
		break;
	case 16:
		*(volatile u16 *)p = ((r >> (8 - s->rl)) << s->ro) |
				     ((g >> (8 - s->gl)) << s->go) |
				     ((b >> (8 - s->bl)) << s->bo);
		break;
	}
}

static void sr_rect(struct sr_screen *s, int x, int y, int w, int h, u32 rgb)
{
	int i, j;

	for (j = 0; j < h; j++)
		for (i = 0; i < w; i++)
			sr_px(s, x + i, y + j, rgb);
}

static int sr_glyph(struct sr_screen *s, const struct panic_font *f,
		    int x, int y, char c, u32 rgb)
{
	const u32 *rows;
	unsigned int gx, gy;

	if (c < 32 || c > 126)
		c = '?';
	rows = f->rows[c - 32];
	for (gy = 0; gy < f->h; gy++)
		for (gx = 0; gx < f->w; gx++)
			if (rows[gy] & (1u << (f->w - 1 - gx)))
				sr_px(s, x + (int)gx, y + (int)gy, rgb);
	return (int)f->w;
}

static void sr_text(struct sr_screen *s, const struct panic_font *f,
		    int x, int y, const char *text, u32 rgb)
{
	while (*text) {
		sr_glyph(s, f, x, y, *text, rgb);
		x += f->w;
		text++;
	}
}

/* ---- the QR code ---------------------------------------------------- */

static u8 sr_qr[qrcodegen_BUFFER_LEN_MAX];
static u8 sr_qr_tmp[qrcodegen_BUFFER_LEN_MAX];

static int sr_draw_qr(struct sr_screen *s, int x0, int y0, int avail)
{
	int size = qrcodegen_getSize(sr_qr);
	int quiet = 4;
	int modules = size + 2 * quiet;
	int scale = avail / modules;
	int x, y, mx, my;

	scale = scale < 2 ? 2 : scale;
	if (scale * modules > avail)
		scale = avail / modules;
	if (scale < 1)
		return 0;
	sr_rect(s, x0, y0, scale * modules, scale * modules, 0xffffff);
	for (y = 0; y < size; y++)
		for (x = 0; x < size; x++)
			if (qrcodegen_getModule(sr_qr, x, y))
				for (my = 0; my < scale; my++)
					for (mx = 0; mx < scale; mx++)
						sr_px(s, x0 + (quiet + x) * scale + mx,
						      y0 + (quiet + y) * scale + my, 0x000000);
	return scale * modules;
}

/* ---- the screen ----------------------------------------------------- */

static char sr_report[SR_REPORT_BYTES];
static const char *sr_lines[40];
static const struct panic_font *sr_line_font[40];
static int sr_nlines;

/*
 * Break one paragraph into lines that fit maxpx. The text is copied into
 * our own storage: callers pass string literals and those live in .rodata.
 */
static char sr_lbuf[40][96];

static void sr_wrap(const struct panic_font *f, const char *text, int maxpx)
{
	int per = (maxpx / (int)f->w) > 0 ? maxpx / (int)f->w : 1;
	size_t n = 0;

	while (*text && sr_nlines < 40) {
		int cols = 0, last_space = -1;

		while (*text == ' ')
			text++;
		if (!*text)
			break;
		n = 0;
		while (*text && cols < per && n < sizeof(sr_lbuf[0]) - 1) {
			sr_lbuf[sr_nlines][n++] = *text;
			if (*text == ' ')
				last_space = (int)n - 1;
			text++;
			cols++;
		}
		if (*text && last_space > 0) {
			/* rewind to the last space so words are not cut */
			text -= (int)n - last_space - 1;
			n = last_space;
			while (n > 0 && sr_lbuf[sr_nlines][n - 1] == ' ')
				n--;
		}
		sr_lbuf[sr_nlines][n] = '\0';
		sr_lines[sr_nlines] = sr_lbuf[sr_nlines];
		sr_line_font[sr_nlines++] = f;
	}
}

/*
 * Build the text the QR code carries. The log tail is capped at tail bytes
 * so the code stays sparse enough to be read off a photo of the screen.
 */
static size_t sr_build_report(char *dst, size_t cap, const char *reason,
			      size_t tail, size_t *tail_out)
{
	size_t used, got;

	used = scnprintf(dst, cap,
			 "SILICRAB LINUX 0.1 \"SiC\" -- KERNEL PANIC REPORT\n"
			 "version: %s %s %s\n"
			 "cpu%u, uptime %llus\n"
			 "reason: %s\n"
			 "dump: kernel log ring buffer, %u bytes, RAM only --\n"
			 "this report is what the dump holds; scan it before\n"
			 "powering off.\n"
			 "--- kernel log tail ---\n",
			 utsname()->sysname, utsname()->release,
			 utsname()->machine, raw_smp_processor_id(),
			 ktime_get_boottime_seconds(),
			 reason ? reason : "(none)", SR_LOG_BYTES);
	if (used >= cap - 2)
		return cap - 1;
	if (tail > cap - used - 1)
		tail = cap - used - 1;
	got = sr_log_copy(dst + used, tail);
	/* the window usually starts mid-line: drop that fragment */
	{
		char *nl = memchr(dst + used, '\n', got);

		if (nl && nl + 1 < dst + used + got) {
			size_t skip = nl + 1 - (dst + used);

			memmove(dst + used, nl + 1, got - skip);
			got -= skip;
		}
	}
	*tail_out = got;
	used += got;
	if (!got) {
		got = scnprintf(dst + used, cap - used,
				"(the log ring was empty)\n");
		used += got;
	}
	dst[used] = '\0';
	return used;
}

void silicrab_panic_screen(const char *reason)
{
	static const size_t tails[] = { 1500, 1200, 900, 700, 500, 350, 200, 0 };
	struct sr_screen sc = { 0 };
	struct fb_info *info = sr_fb;
	size_t used = 0, log_bytes = 0;
	int i, y, margin, qrbox, qr_x, textw, scale, drawn = 0, min_scale;
	unsigned int k;

	reason = sr_remember_reason(reason);

	if (!info || !info->var.bits_per_pixel)
		goto no_screen;

	sr_cursor_off();
	{
		const u8 *base = info->screen_base ? (const u8 *)info->screen_base
						   : (const u8 *)info->screen_buffer;
		if (!base)
			goto no_screen;
		sc.base = base;
	}
	sc.stride = info->fix.line_length;
	sc.w = info->var.xres;
	sc.h = info->var.yres;
	sc.bpp = info->var.bits_per_pixel;
	sc.ro = info->var.red.offset;
	sc.rl = info->var.red.length ? info->var.red.length : 8;
	sc.go = info->var.green.offset;
	sc.gl = info->var.green.length ? info->var.green.length : 8;
	sc.bo = info->var.blue.offset;
	sc.bl = info->var.blue.length ? info->var.blue.length : 8;

	/* the whole panel goes blue first, so nothing of the console shows */
	sr_rect(&sc, 0, 0, sc.w, sc.h, 0x0078d7);

	/*
	 * Layout: the words on the left, the code on the right taking as much
	 * of the panel as it can. A dense code saves bytes but costs module
	 * size, and module size is what makes it readable from a photo, so
	 * the log tail is shortened until the modules are big enough.
	 */
	margin = sc.w / 24;
	if (margin < 16)
		margin = 16;
	qrbox = sc.w * 56 / 100;
	if (qrbox > sc.h - 2 * margin)
		qrbox = sc.h - 2 * margin;
	qr_x = sc.w - margin - qrbox;
	textw = qr_x - 2 * margin;
	if (textw < sc.w / 3)
		textw = sc.w / 3;

	min_scale = qrbox >= 400 ? 4 : 3;
	for (k = 0; k < ARRAY_SIZE(tails); k++) {
		used = sr_build_report(sr_report, SR_REPORT_BYTES, reason, tails[k],
				       &log_bytes);
		if (!qrcodegen_encodeText(sr_report, sr_qr_tmp, sr_qr,
					  qrcodegen_Ecc_LOW, qrcodegen_VERSION_MIN,
					  qrcodegen_VERSION_MAX,
					  qrcodegen_Mask_AUTO, true))
			continue;
		scale = qrbox / (qrcodegen_getSize(sr_qr) + 8);
		if (scale >= min_scale || k == ARRAY_SIZE(tails) - 1)
			break;
	}

	/* words */
	y = margin;
	{
		sr_nlines = 0;
		sr_wrap(&panic_font_big,
			"hey! looks like ur silicrab linux hit a kernel panic!",
			textw);
		for (i = 0; i < sr_nlines; i++) {
			sr_text(&sc, sr_line_font[i], margin, y, sr_lines[i], 0xffffff);
			y += sr_line_font[i]->h + 8;
		}
	}
	y += 14;
	{
		const char *ways[] = {
			"here are some ways to fix it:",
			"1. try rebooting ur device",
			"2. try reinstalling silicrab linux",
			"3. try sending the QR code below to the dev, they might be able to help u out",
		};

		for (k = 0; k < ARRAY_SIZE(ways); k++) {
			u32 col = k == 0 ? 0xd6e2ff : 0xffffff;

			sr_nlines = 0;
			sr_wrap(&panic_font_small, ways[k], textw);
			for (i = 0; i < sr_nlines; i++) {
				sr_text(&sc, sr_line_font[i], margin, y, sr_lines[i], col);
				y += sr_line_font[i]->h + 5;
			}
			y += 6;
		}
	}

	/* the code itself */
	drawn = sr_draw_qr(&sc, qr_x, margin, qrbox);
	if (drawn) {
		char cap[128];

		scnprintf(cap, sizeof(cap),
			  "scan me: panic reason + %u bytes of boot log",
			  (unsigned int)log_bytes);
		sr_nlines = 0;
		sr_wrap(&panic_font_small, cap, qrbox);
		for (i = 0; i < sr_nlines; i++)
			sr_text(&sc, sr_line_font[i], qr_x, margin + drawn + 8 + i * (panic_font_small.h + 4),
				sr_lines[i], 0xd6e2ff);
	}
no_screen:
	sr_cursor_off();
	/*
	 * The fbdev emulation paints into a shadow buffer. Console output only
	 * reaches the screen via a scheduled work, and a panicked kernel has no
	 * workqueues left, so ask drm for a synchronous blit first and keep the
	 * fbdefio path as the fallback for plain framebuffers.
	 */
	if (drm_fb_helper_panic_flush(info)) {
		sr_push_drm++;
	} else if (info && info->fbdefio) {
		sr_push_fb++;
		fb_deferred_io_flush_all(info);
	}
}
