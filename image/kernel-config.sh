#!/bin/bash
# Configure a minimal Linux 6.6 for the Silicrab live image.
# Start from tinyconfig (nothing), then switch on exactly what PID 1 + a shell
# on ttyS0 + an initramfs need. Anything not listed here stays off, which is why
# the image builds and boots in seconds.
set -euo pipefail
cd "${1:?usage: kernel-config.sh <linux-source-dir>}"

make tinyconfig
scripts/config --enable 64BIT
scripts/config --enable X86_64
scripts/config --enable PRINTK
scripts/config --enable TTY
scripts/config --enable VT
scripts/config --enable VT_CONSOLE
scripts/config --enable VGA_CONSOLE
# A machine you install onto has to accept typing. tinyconfig leaves the whole
# input stack off, so tty0 gets no keystrokes and the installer's menu moves
# for nobody; PS/2 covers the emulated machine and every real one whose USB
# keyboard the firmware presents as PS/2.
scripts/config --enable INPUT
scripts/config --enable INPUT_KEYBOARD
scripts/config --enable SERIO
scripts/config --enable SERIO_I8042
scripts/config --enable KEYBOARD_ATKBD
scripts/config --enable UNIX98_PTYS
scripts/config --enable SERIAL_8250
scripts/config --enable SERIAL_8250_CONSOLE
scripts/config --enable SERIAL_8250_PNP
scripts/config --enable LEGACY_PTYS
scripts/config --enable DEVTMPFS
scripts/config --enable DEVTMPFS_MOUNT
scripts/config --enable TMPFS
scripts/config --enable PROC_FS
scripts/config --enable SYSFS
scripts/config --enable BLK_DEV_INITRD
scripts/config --enable RD_GZIP
# The installer paints a real framebuffer instead of VGA text: vesafb for the
# screen, evdev for the keyboard and mouse behind it.
scripts/config --enable FB
# vesafb only exists when the bootloader handed us a VBE mode. On machines where
# GRUB stays in text mode (or the firmware refuses 1024x768x32) there is then no
# /dev/fb0 at all, and the console falls back to 80x25 -- tiny, and no terminal
# of ours can fix it. bochs-drm sets a mode on QEMU's stdvga by itself.
scripts/config --enable DRM
scripts/config --enable DRM_KMS_HELPER
scripts/config --enable DRM_GEM_SHMEM_HELPER
scripts/config --enable DRM_BOCHS
scripts/config --enable DRM_FBDEV_EMULATION
scripts/config --enable VT_HW_CONSOLE_BINDING
scripts/config --enable FB_VESA
scripts/config --enable FB_CFB_FILLRECT
scripts/config --enable FB_CFB_COPYAREA
scripts/config --enable FB_CFB_IMAGEBLIT
# On a UEFI machine the firmware hands over a GOP framebuffer, so efifb is the
# reliable path there: vesafb needs a VBE mode that only a BIOS bootloader can
# set, and that turned out to be the thing that never happened.
# ACPI depends on PCI, and EFI depends on ACPI: without PCI, olddefconfig
# silently drops all three and the kernel has no EFI stub on UEFI firmware.
scripts/config --enable PCI
scripts/config --enable ACPI
scripts/config --enable EFI
scripts/config --enable EFI_STUB
scripts/config --enable FB_EFI
scripts/config --enable FRAMEBUFFER_CONSOLE
scripts/config --enable FRAMEBUFFER_CONSOLE_DEFERRED_TAKEOVER
scripts/config --enable DUMMY_CONSOLE
# Font symbols are lower-case in Kconfig (FONT_8x16, FONT_TER16x32), so the
# all-caps spelling is accepted by scripts/config and then dropped without a
# word.  8x16 at 1024x768 is tiny; the text console asks for Terminus 16x32 via
# fbcon=font:TER16x32 on the kernel command line.
scripts/config --enable FONT_SUPPORT
scripts/config --enable FONTS
scripts/config --enable FONT_8x16
# FONT_TER16x32 has to be flipped by hand (scripts/config quietly ignores the
# lower-case name), and only after the first olddefconfig: the line does not
# even exist in .config while FONTS is still off.  See the tail of this file.
# Diagnostic output has to survive a console that never finishes taking over:
# earlyprintk writes through the firmware (EFI) or the UART before printk's
# consoles exist at all, which is how we find out where a silent boot stops.
scripts/config --enable EARLY_PRINTK
scripts/config --enable EARLY_PRINTK_EFI
# A live medium that can reach a repository is worth more than one that cannot:
# the socket layer, TCP/IP and the two NICs QEMU and real machines present. The
# DHCP client in userland is a plain UDP broadcast, so INET is all it needs.
scripts/config --enable NET
scripts/config --enable INET
scripts/config --enable UNIX
scripts/config --enable PACKET
# E1000 sits behind "if NETDEVICES" and "if NET_VENDOR_INTEL": asking for the
# driver alone leaves olddefconfig free to drop it, which is exactly what it did.
scripts/config --enable NETDEVICES
scripts/config --enable NET_VENDOR_INTEL
scripts/config --enable E1000
# virtio drivers are gated by VIRTIO_MENU, same story as NET_VENDOR_INTEL.
scripts/config --enable VIRTIO_MENU
scripts/config --enable VIRTIO_NET
scripts/config --enable VIRTIO_BLK
scripts/config --enable INPUT_EVDEV
scripts/config --enable BINFMT_ELF
scripts/config --enable BINFMT_SCRIPT
scripts/config --enable MULTIUSER
scripts/config --enable FUTEX
scripts/config --enable EPOLL
scripts/config --enable SIGNALFD
scripts/config --enable TIMERFD
scripts/config --enable EVENTFD
scripts/config --enable SHMEM
scripts/config --enable ELF_CORE
scripts/config --enable PROC_SYSCTL
scripts/config --enable MODULES 2>/dev/null || true
scripts/config --disable MODULES
# The live image does not need storage, but an *installed* system boots this
# same kernel straight off a disk, so the disk stack has to be built in:
# PCI + libata (QEMU's PIIX IDE, real SATA), virtio-blk, SCSI mid-layer, the
# DOS partition parser and ext2 (we format with our own mkfs.ext2).
scripts/config --enable BLOCK
scripts/config --enable PCI
scripts/config --enable PCI_MSI
scripts/config --enable SCSI
scripts/config --enable BLK_DEV_SD
scripts/config --enable ATA
scripts/config --enable ATA_PIIX
scripts/config --enable ATA_GENERIC
scripts/config --enable SATA_AHCI
scripts/config --enable VIRTIO
scripts/config --enable VIRTIO_PCI
scripts/config --enable VIRTIO_BLK
scripts/config --enable EXT2_FS
scripts/config --enable MSDOS_PARTITION
scripts/config --enable ISO9660_FS
scripts/config --enable KALLSYMS
scripts/config --enable JUMP_LABEL
scripts/config --enable CRC32 2>/dev/null || true
# The panic screen can only be tried by panicking, and the honest trigger is
# the one every kernel developer uses: SysRq's "c". It is a live medium with a
# root shell, so the switch being on does not widen anything a user could not
# already do.
scripts/config --enable MAGIC_SYSRQ
# the panic screen finds the framebuffer through the fb notifier chain
scripts/config --enable FB_NOTIFY
scripts/config --set-val MAGIC_SYSRQ_DEFAULT_ENABLE 0x1
make olddefconfig
# Second pass: the Terminus font only shows up in .config once FONTS is on,
# which happens during the olddefconfig above.  Flip it, then settle again.
sed -i 's/^# CONFIG_FONT_TER16x32 is not set$/CONFIG_FONT_TER16x32=y/' .config
make olddefconfig
