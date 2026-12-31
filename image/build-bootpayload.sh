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
# The embedded config deliberately does two things. It points at the real
# /boot/grub/grub.cfg so the installed system's boot menu is what decides, and
# it also keeps a fallback entry: if the config cannot be read (the usual
# reason is a GRUB module that failed to load), the disk still boots instead of
# stopping at an empty menu that waits for a keypress forever.
embed=$(mktemp)
cat > "$embed" <<'EOF'
set prefix=(hd0,msdos1)/boot/grub
insmod biosdisk
insmod part_msdos
insmod ext2
set root=(hd0,msdos1)
if [ -f /boot/grub/grub.cfg ]; then
    configfile /boot/grub/grub.cfg
fi
set timeout=0
set default=0
menuentry "Silicrab Linux 0.1 (SiC)" {
    set root=(hd0,msdos1)
    linux /boot/bzImage root=/dev/sda1 rw rootfstype=ext2 console=tty0 console=ttyS0,115200 quiet
}
EOF

grub-mkimage -O i386-pc -o "$out/core.img" \
    -p '(hd0,msdos1)/boot/grub' \
    -c "$embed" \
    biosdisk part_msdos ext2 normal linux configfile echo test ls cat
rm -f "$embed"

install -m644 "$moduledir/boot.img" "$out/boot.img"

echo "wrote $out/boot.img ($(stat -c%s "$out/boot.img") bytes)"
echo "wrote $out/core.img ($(stat -c%s "$out/core.img") bytes, $(($(stat -c%s "$out/core.img") / 512 + 1)) sectors)"
