#!/usr/bin/env python3
"""Bake an anti-aliased ASCII glyph atlas from a TrueType file into installer/fonts.bin.

The installer runs on a bare framebuffer with no font stack, no X, no libc, so
the glyph bitmaps travel inside the binary. Grayscale coverage per pixel (not a
1-bit bitmap) is what makes the text look like text instead of blocks.

Format (little endian):
  "SFON" u8 version u8 nsets
  per set: u16 cellW u16 cellH u16 ascent u16 pad
           n glyphs: u16 advance, u8[cellW*cellH] coverage
  nsets is always 2 (body + display).
"""
import sys, struct
from PIL import Image, ImageDraw, ImageFont

OUT = sys.argv[1] if len(sys.argv) > 1 else "installer/fonts.bin"
FONT = "/usr/share/fonts/truetype/lato/Lato-Medium.ttf"
SIZES = [13, 19, 35]             # small, body, display
FIRST, LAST = 32, 126            # printable ASCII
PAD = 1

def build(path, size):
    f = ImageFont.truetype(path, size)
    asc, desc = f.getmetrics()
    cell_h = asc + desc + PAD * 2
    adv = []
    for c in range(FIRST, LAST + 1):
        adv.append(int(round(f.getlength(chr(c)))) + PAD * 2)
    cell_w = max(adv)
    n = LAST - FIRST + 1
    bitmap = bytearray()
    for i, c in enumerate(range(FIRST, LAST + 1)):
        img = Image.new("L", (cell_w, cell_h), 0)
        d = ImageDraw.Draw(img)
        d.text((PAD, PAD), chr(c), font=f, fill=255)
        bitmap += img.tobytes()
    return dict(w=cell_w, h=cell_h, asc=asc, adv=adv, n=n, bitmap=bytes(bitmap))

sets = [build(FONT, s) for s in SIZES]
out = bytearray(b"SFON" + bytes([1, len(sets)]))
for s in sets:
    out += struct.pack("<HHHH", s["w"], s["h"], s["asc"], s["n"])
    out += struct.pack("<%dH" % s["n"], *s["adv"])
    out += s["bitmap"]
with open(OUT, "wb") as fh:
    fh.write(out)
print("%s: %d bytes, cells %s" % (OUT, len(out), [(s["w"], s["h"]) for s in sets]))
