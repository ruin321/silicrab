#!/bin/bash
# Build the two GRUB binaries an installation needs, using the same GRUB the
# live ISO boots from: no second boot loader, no grub-install at install time
# (which would need a working target /boot and a shell to drive it).
#
#   boot.img  - 512-byte MBR stage, written to sector 0
#   core.img  - BIOS stage 1.5 + modules, written to sector 1
#
# The prefix is baked for a whole-disk install: first partition, /boot/grub.
#
# Requirements on the build host: grub-pc-bin (grub-mkimage, boot.img).
# Usage: ./build-bootpayload.sh [outdir]
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$here/out}
mkdir -p "$out"

mkdir_bin=$(command -v grub-mkimage || true)
[ -n "$mkdir_bin" ] || { echo "grub-mkimage not found (install grub-pc-bin)" >&2; exit 1; }

moduledir=""
for d in /usr/lib/grub/i386-pc /usr/lib/grub/i386-pc-bin; do
    [ -d "$d" ] && moduledir=$d && break
done
[ -n "$moduledir" ] || { echo "grub i386-pc modules not found (install grub-pc-bin)" >&2; exit 1; }

# biosdisk: read sectors from the BIOS; part_msdos: find msdos1; ext2: read the
# rootfs; normal+linux+configfile: parse grub.cfg and boot a bzImage.
grub-mkimage -O i386-pc -o "$out/core.img" \
    -p '(hd0,msdos1)/boot/grub' \
    -c /dev/null \
    biosdisk part_msdos ext2 normal linux configfile echo test ls cat

install -m644 "$moduledir/boot.img" "$out/boot.img"

echo "wrote $out/boot.img ($(stat -c%s "$out/boot.img") bytes)"
echo "wrote $out/core.img ($(stat -c%s "$out/core.img") bytes, $(($(stat -c%s "$out/core.img") / 512 + 1)) sectors)"
