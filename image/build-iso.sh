#!/bin/bash
# Wrap the live kernel + initramfs into a bootable ISO (BIOS + UEFI) so the
# distro can be started from VirtualBox / VMware / a USB stick / QEMU -cdrom
# without passing -kernel/-initrd by hand.
#
# Requirements on the build host: grub-mkrescue (grub-pc-bin + grub-efi-amd64-bin
# + xorriso + mtools).
#
# Usage: ./build-iso.sh [outdir]
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$here/out}
ver=0.1

[ -f "$out/bzImage" ] || { echo "missing $out/bzImage (run build-image.sh first)" >&2; exit 1; }
[ -f "$out/silicrab-initramfs.cpio.gz" ] || { echo "missing $out/silicrab-initramfs.cpio.gz" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
root="$work/iso"
mkdir -p "$root/boot/grub"

cp "$out/bzImage" "$root/boot/bzImage"
cp "$out/silicrab-initramfs.cpio.gz" "$root/boot/silicrab-initramfs.cpio.gz"

cat > "$root/boot/grub/grub.cfg" <<'EOF'
set timeout=5
set default=0
# a graphical installer needs a real framebuffer: GRUB sets a VBE mode and the
# kernel inherits it through screen_info, so vesafb has something to map.
insmod all_video
# gfxterm is what actually switches the video card: without a graphics terminal,
# GRUB stays in text mode and gfxpayload=keep has no mode to hand to the kernel,
# so vesafb never probes and a BIOS machine gets the text installer.
insmod gfxterm
set gfxmode=1024x768x32
set gfxpayload=keep
terminal_output gfxterm

# The default entry boots quietly: a medium that scrolls initcall_debug output
# over the screen only to have the installer paint over it looks like a fault.
# fbcon=nodefer fbcon=font:TER16x32 lets fbcon take the console immediately, so if anything does go
# wrong the message is on the panel instead of lost in a graphics mode.
# The diagnostics entries below keep loglevel 8 + initcall_debug for that job.
menuentry "Silicrab Linux 0.1 (SiC) - live" {
    linux /boot/bzImage console=ttyS0,115200 console=tty0 quiet loglevel=3 consoleblank=0 fbcon=nodefer fbcon=font:TER16x32
    initrd /boot/silicrab-initramfs.cpio.gz
}

menuentry "Silicrab Linux 0.1 (SiC) - live (sx terminal)" {
    linux /boot/bzImage console=ttyS0,115200 console=tty0 quiet loglevel=3 consoleblank=0 fbcon=nodefer fbcon=font:TER16x32 sx.console=sx
    initrd /boot/silicrab-initramfs.cpio.gz
}

menuentry "Silicrab Linux 0.1 (SiC) - live (text installer)" {
    linux /boot/bzImage console=ttyS0,115200 console=tty0 quiet loglevel=3 consoleblank=0 fbcon=nodefer fbcon=font:TER16x32 sx.install=text
    initrd /boot/silicrab-initramfs.cpio.gz
}

menuentry "Silicrab Linux 0.1 (SiC) - live (shell, no installer)" {
    linux /boot/bzImage console=ttyS0,115200 console=tty0 quiet loglevel=3 consoleblank=0 fbcon=nodefer fbcon=font:TER16x32 sx.install=off
    initrd /boot/silicrab-initramfs.cpio.gz
}

menuentry "Silicrab Linux 0.1 (SiC) - live (graphics diagnostics)" {
    linux /boot/bzImage console=ttyS0,115200 console=tty0 ignore_loglevel initcall_debug earlyprintk=serial,ttyS0,115200 fbcon=font:TER16x32
    initrd /boot/silicrab-initramfs.cpio.gz
}

menuentry "Silicrab Linux 0.1 (SiC) - live (UEFI diagnostics)" {
    linux /boot/bzImage console=ttyS0,115200 console=tty0 ignore_loglevel initcall_debug earlyprintk=efi,keep fbcon=font:TER16x32
    initrd /boot/silicrab-initramfs.cpio.gz
}

menuentry "Silicrab Linux 0.1 (SiC) - live (no framebuffer)" {
    linux /boot/bzImage console=ttyS0,115200 console=tty0 ignore_loglevel initcall_debug video=vesafb:off video=efifb:off fbcon=font:TER16x32
    initrd /boot/silicrab-initramfs.cpio.gz
}

menuentry "Silicrab Linux 0.1 (SiC) - live (serial console only)" {
    linux /boot/bzImage console=ttyS0,115200 ignore_loglevel initcall_debug fbcon=font:TER16x32
    initrd /boot/silicrab-initramfs.cpio.gz
}
EOF

grub-mkrescue -o "$out/silicrab-live-$ver.iso" "$root" \
    -- -volid SILICRAB 2>"$work/grub.err" || { cat "$work/grub.err" >&2; exit 1; }

echo "wrote $out/silicrab-live-$ver.iso ($(du -h "$out/silicrab-live-$ver.iso" | cut -f1))"
echo "boot it with: qemu-system-x86_64 -cdrom $out/silicrab-live-$ver.iso -m 256M -nographic"
