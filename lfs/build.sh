#!/bin/bash
# lfs/build.sh -- drive the whole bootstrap in order.
#
#   sudo ./lfs/build.sh                  # everything, 00 -> 11
#   sudo ./lfs/build.sh --from 04        # resume at glibc
#   LFS_DRY=1 ./lfs/build.sh             # print the command sequence, change nothing
#
# Stages 01-07 build the cross toolchain and temporary utilities and need root.
# Stage 08 drops you into a chroot; run 09, 10 inside it. 11 packs the result.
set -uo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
FROM=${FROM:-00}
TO=${TO:-11}
LFS=${LFS:-/mnt/silicrab}
JOBS=${JOBS:-$(nproc)}
LFS_DRY=${LFS_DRY:-0}

while [ $# -gt 0 ]; do
	case "$1" in
	--from) FROM=$2; shift 2 ;;
	--to) TO=$2; shift 2 ;;
	-h|--help) sed -n '2,12p' "$0"; exit 0 ;;
	*) echo "unknown option $1"; exit 1 ;;
	esac
done

STAGES=(
	00-preflight.sh
	01-binutils-pass1.sh
	02-gcc-pass1.sh
	03-linux-api-headers.sh
	04-glibc.sh
	05-libstdcxx.sh
	06-gcc-pass2.sh
	07-temp-tools.sh
	08-chroot.sh
	09-final-system.sh
	10-kernel-boot.sh
	11-mkrootfs.sh
)

for s in "${STAGES[@]}"; do
	n=${s%%-*}
	if [ "$n" \< "$FROM" ] || [ "$n" \> "$TO" ]; then continue; fi
	case "$n" in
	09|10)
		echo ">> $s runs inside the chroot: enter it with ./lfs/08-chroot.sh and run the script from /sources"
		continue
		;;
	esac
	echo "============================================================"
	echo ">> $s"
	LFS="$LFS" JOBS="$JOBS" LFS_DRY="$LFS_DRY" "$HERE/$s" || {
		echo "stage $s failed"
		exit 1
	}
done
