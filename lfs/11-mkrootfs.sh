#!/bin/bash
# lfs/11-mkrootfs.sh -- pack $LFS into a runnable disk image.
#
#   sudo LFS=/mnt/silicrab ./lfs/11-mkrootfs.sh
#
# Produces:
#   work/silicrab-rootfs.tar.gz   the raw root tree
#   work/silicrab.img             an ext4 image you can boot in QEMU
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "11 root filesystem image"
need_root

OUT=${OUT:-$BUILDROOT}
run mkdir -p "$OUT"

msg "tarball"
if [ "$LFS_DRY" != 1 ]; then
	( cd "$LFS" && tar --numeric-owner -czpf "$OUT/silicrab-rootfs.tar.gz" . )
	echo "  $(du -h "$OUT/silicrab-rootfs.tar.gz" | cut -f1) $OUT/silicrab-rootfs.tar.gz"
fi

msg "ext4 image"
if [ "$LFS_DRY" != 1 ]; then
	used=$(du -sm "$LFS" | cut -f1)
	size=$((used + used / 2 + 256))   # 1.5x + 256 MiB headroom
	echo "  filesystem will be ${size} MiB (payload ${used} MiB)"
	rm -f "$OUT/silicrab.img"
	truncate -s "${size}M" "$OUT/silicrab.img"
	mkfs.ext4 -q -L silicrab -d "$LFS" "$OUT/silicrab.img"
	e2fsck -fy "$OUT/silicrab.img" >/dev/null || true
	echo "  $OUT/silicrab.img"
fi

msg "next: ./lfs/run-qemu.sh"
