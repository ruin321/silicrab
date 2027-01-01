#!/usr/bin/env python3
"""Bake the terminal font atlas (userland/font.bin) from system TrueType files.

The console sx draws itself runs on a bare framebuffer: no fontconfig, no
FreeType, no libc. So the glyphs travel inside the binary as 8-bit coverage
maps -- grayscale, not 1-bit bitmaps, because that is the difference between
text and a wall of blocks on a 1024x768 panel.

Layout (little endian):
  gzip( u8 version u8 nsets ... )
  per set:
    u16 cellW u16 cellH u16 ascent u16 advance      -- the fixed cell
    u16 nLatin u16 nWide
    u32 rune   * nWide                              -- sorted, table for wide glyphs
    u8[cellW*cellH] * nLatin                        -- Latin 32..255, in order
    u8[2*advance*cellH] * nWide                     -- one bitmap per wide rune

Latin covers 32..255; box drawing, arrows and the symbols a shell actually
prints are baked as "wide" entries too (they are drawn at normal advance, the
wide slot only fixes their cell width to 2*advance... no: those go in the Latin
table by codepoint, see EXTRA below).

Usage: mkfont.py [--mono DejaVuSansMono.ttf] [--cjk NotoSansCJK.ttc] [out]
"""
import os
import struct
import sys

try:
    from PIL import Image, ImageDraw, ImageFont
except ImportError:
    sys.exit("mkfont.py needs Pillow (apt-get install python3-pil)")

MONO = "/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf"
CJK = "/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc"
SIZES = [14, 18, 24]
# Extra glyphs baked into the "cell" table alongside 32..255, keyed by rune.
EXTRA = (
    [0x2500 + i for i in range(0x00, 0x30)]      # box drawing U+2500..U+252F
    + [0x2550 + i for i in range(0, 0x20)]       # double box drawing
    + [0x2580 + i for i in range(0, 0x20)]       # block elements
    + [0x2190 + i for i in range(0, 0x10)]       # arrows
    + [0x2022, 0x2026, 0x2713, 0x2717, 0x00b7, 0x00d7, 0x00b1]
)
# GB2312 level 1: the 3755 hanzi people actually type. Wide set 2 is the
# punctuation and fullwidth forms around them.
def gb2312_level1():
    out = []
    for hi in range(0xB0, 0xF8):
        for lo in range(0xA1, 0xFF):
            try:
                ch = bytes([hi, lo]).decode("gb2312")
            except UnicodeDecodeError:
                continue
            out.append(ord(ch))
    return sorted(set(out))


def wide_runes():
    extra = [c for c in range(0x3000, 0x3040)]          # CJK punctuation
    extra += [c for c in range(0xFF01, 0xFF61)]          # fullwidth forms
    return sorted(set(gb2312_level1() + extra))


def bake(font_path, px, index=0):
    font = ImageFont.truetype(font_path, px, index=index)
    asc, desc = font.getmetrics()
    cell_h = asc + desc + 1
    adv = max(int(round(font.getlength(chr(c)))) for c in range(32, 127)) + 1
    return font, asc, cell_h, adv


def bitmap(font, ch, w, h, ascent):
    img = Image.new("L", (w, h), 0)
    d = ImageDraw.Draw(img)
    # baseline at `ascent`; glyph boxes are allowed to overhang a little
    d.text((w / 2, ascent), ch, font=font, fill=255, anchor="ms")
    return img.tobytes()


def main():
    args = sys.argv[1:]
    mono, cjk = MONO, CJK
    out = "userland/font.bin"
    if "--mono" in args:
        mono = args[args.index("--mono") + 1]
    if "--cjk" in args:
        cjk = args[args.index("--cjk") + 1]
    if args and not args[-1].startswith("--"):
        out = args[-1]

    wide = wide_runes()
    blob = bytearray()
    blob += bytes([1, len(SIZES)])
    for px in SIZES:
        font, asc, cell_h, adv = bake(mono, px)
        latin = list(range(32, 256)) + EXTRA
        latin = sorted(set(latin))
        blob += struct.pack("<HHHHHH", adv, cell_h, asc, adv, len(latin), len(wide))
        blob += b"".join(struct.pack("<I", r) for r in wide)
        for r in latin:
            blob += bitmap(font, chr(r), adv, cell_h, asc)
        if os.path.exists(cjk):
            cfont = ImageFont.truetype(cjk, px, index=0)
            for r in wide:
                blob += bitmap(cfont, chr(r), 2 * adv, cell_h, asc)
        else:
            # no CJK font on this builder: bake empty cells, the terminal then
            # draws a hollow box instead of disappearing
            blank = bytes(2 * adv * cell_h)
            blob += blank * len(wide)
    os.makedirs(os.path.dirname(out) or ".", exist_ok=True)
    # The atlas is mostly zeros (coverage maps of thin strokes), so the binary
    # carries it gzipped and the terminal inflates it once at startup.
    import gzip
    packed = gzip.compress(bytes(blob), 9)
    with open(out, "wb") as f:
        f.write(packed)
    print("wrote %s (%.1f MiB packed, %.1f MiB raw, %d wide glyphs per set)"
          % (out, len(packed) / 1048576, len(blob) / 1048576, len(wide)))


if __name__ == "__main__":
    main()
