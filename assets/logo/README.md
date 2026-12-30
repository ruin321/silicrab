# Silicrab logo — SiC crystal

`sic-crystal.png` is the master (1536×1536 RGBA). Everything else is a
LANCZOS downscale padded onto a transparent square so the mark sits on the
same optical centre at every size.

Sizes are provided for `/usr/share/icons/hicolor/<size>/apps/silicrab.png`:

    512 256 128 64 48 32 16

Palette (keep these exact values everywhere — terminal theme, docs, repo page):

| role        | value     |
|-------------|-----------|
| deep green  | `#0F3D32` |
| mint        | `#6FD3A6` |
| near black  | `#061A16` |

Below 32px the crystal's facet gradients turn to mush; use `sic-32.png` and
`sic-16.png` which are baked from the same master but read as a single dark
faceted shape, which is what the small sizes need.
