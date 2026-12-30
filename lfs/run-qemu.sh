#!/bin/bash
# lfs/run-qemu.sh -- boot the image produced by 11-mkrootfs.sh headless on a
# serial console. Ctrl-A X to quit.
set -euo pipefail

PROJ=$(cd "$(dirname "$0")/.." && pwd)
IMG=${IMG:-$PROJ/lfs/work/silicrab.img}
MEM=${MEM:-1024}
KERNEL=${KERNEL:-}

[ -f "$IMG" ] || { echo "no image at $IMG (run lfs/11-mkrootfs.sh first)"; exit 1; }

qemu_args=(
	-m "$MEM"
	-smp 2
	-drive "file=$IMG,format=raw,if=virtio"
	-netdev user,id=n0 -device virtio-net-pci,netdev=n0
	-nographic
	-no-reboot
)
[ -n "$KERNEL" ] && qemu_args+=(-kernel "$KERNEL" -append "root=/dev/vda1 rw console=ttyS0")

echo "booting $IMG ..."
exec qemu-system-x86_64 "${qemu_args[@]}"
