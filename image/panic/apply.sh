#!/bin/bash
# Splice the panic screen into a pristine kernel tree.
#
#   bash apply.sh /opt/sb/linux-6.6
#
# Idempotent: every edit is guarded by a marker, so running it twice is
# harmless. Three hook points:
#   kernel/printk/printk.c   where a record is filled -> keep the text in RAM
#   kernel/panic.c           just before halt         -> paint the screen
#   kernel/Makefile          link the two new objects
set -e
K=${1:?usage: apply.sh <kernel source dir>}
HERE=$(cd "$(dirname "$0")" && pwd)
[ -d "$K/kernel" ] || { echo "not a kernel tree: $K" >&2; exit 1; }

# --- header both hook sites include ------------------------------------
mkdir -p "$K/include/linux"
cat > "$K/include/linux/silicrab_panic.h" <<'HDR'
/* Silicrab panic screen hooks */
#ifndef SILICRAB_PANIC_H
#define SILICRAB_PANIC_H
#include <linux/types.h>
void silicrab_log_append(const char *text, size_t len);
void silicrab_panic_screen(const char *reason);
struct fb_info;
void silicrab_fb_register(struct fb_info *info);
#endif
HDR

# --- sources -----------------------------------------------------------
cp "$HERE/silicrab_panic.c" "$K/kernel/silicrab_panic.c"
cp "$HERE/panicfont.h" "$K/kernel/panicfont.h"

# qrcodegen expects the hosted C library headers; give it kernel stand-ins
cat > "$K/kernel/qrcodegen_shim.h" <<'SHIM'
/* kernel-side stand-ins for the hosted headers qrcodegen expects */
#ifndef QRCODEGEN_SHIM_H
#define QRCODEGEN_SHIM_H
#include <linux/types.h>
#include <linux/string.h>
#include <linux/limits.h>
#define assert(x) ((void)(x))
#ifndef LONG_MAX
#define LONG_MAX ((long)(~0UL >> 1))
#endif
#ifndef INT16_MAX
#define INT16_MAX ((s16)0x7fff)
#endif
#ifndef INT16_MIN
#define INT16_MIN ((s16)(-32767 - 1))
#endif
static inline long qr_abs(long v) { return v < 0 ? -v : v; }
#undef abs
#undef labs
#define abs(x) qr_abs(x)
#define labs(x) qr_abs(x)
#define uint8_t u8
#define uint16_t u16
#define uint32_t u32
#define uint64_t u64
#define int8_t s8
#define int16_t s16
#define int32_t s32
#endif
SHIM
sed -e 's@#include <assert.h>@#include "qrcodegen_shim.h"@' \
    -e 's@#include <limits.h>@@' \
    -e 's@#include <stdlib.h>@@' \
    -e 's@#include <string.h>@@' \
    "$HERE/qrcodegen.c" > "$K/kernel/qrcodegen.c"
sed -e 's@#include <stdbool.h>@@' \
    -e 's@#include <stddef.h>@@' \
    -e 's@#include <stdint.h>@#include "qrcodegen_shim.h"@' \
    "$HERE/qrcodegen.h" > "$K/kernel/qrcodegen.h"

# --- kernel/Makefile ---------------------------------------------------
grep -q silicrab_panic "$K/kernel/Makefile" || \
    printf '\n# Silicrab panic screen\nobj-y += silicrab_panic.o qrcodegen.o\n' >> "$K/kernel/Makefile"

# --- the two C hook sites ---------------------------------------------
python3 "$HERE/patch_printk.py" "$K"
python3 "$HERE/patch_panic.py"  "$K"
python3 "$HERE/patch_fbmem.py"  "$K"
python3 "$HERE/patch_fbdefio.py" "$K"
python3 "$HERE/patch_drmpush.py" "$K" "$K/include" "$HERE"

echo "applied to $K"
