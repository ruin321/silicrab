#!/bin/bash
# lfs/03-linux-headers.sh -- export the kernel's user-space ABI headers.
# glibc needs them before it can be configured.
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "03 Linux API headers"
need_root

W=$(work linux-headers)
cd "$W"
run tar -xf "$(src linux 6.10.5 tar.xz)"
cd linux-6.10.5

msg "make mrproper && make headers"
run make mrproper
run make headers

msg "keeping only the .h files"
run find usr/include -type f ! -name '*.h' -delete
run cp -rv usr/include "$LFS/usr"

msg "done: $(du -sh "$LFS/usr/include" 2>/dev/null | cut -f1) of headers"
