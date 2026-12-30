#!/bin/bash
# Boot Silicrab in QEMU. Console is serial only, so -nographic is enough.
#
#   ./run-qemu.sh bzImage silicrab-initramfs.cpio.gz
#
# Exit QEMU with Ctrl-A then X.
set -euo pipefail
kernel=${1:?usage: run-qemu.sh <bzImage> <initramfs.cpio.gz>}
initrd=${2:?usage: run-qemu.sh <bzImage> <initramfs.cpio.gz>}

exec qemu-system-x86_64 \
    -kernel "$kernel" \
    -initrd "$initrd" \
    -append "console=ttyS0 quiet" \
    -m 256M -smp 2 \
    -nographic \
    -no-reboot
