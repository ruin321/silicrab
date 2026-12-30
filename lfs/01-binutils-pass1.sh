#!/bin/bash
# lfs/01-binutils-pass1.sh -- cross binutils, installed into $LFS/tools.
# This is the first piece of the new toolchain: it can only produce objects for
# $LFS_TGT and knows nothing about the host's libraries.
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "01 binutils pass 1"
need_root

W=$(work binutils-pass1)
run mkdir -p "$LFS/tools"
cd "$W"
run tar -xf "$(src binutils 2.43.1 tar.xz)"
run mkdir build
cd build

msg "configure"
run ../binutils-2.43.1/configure \
	--prefix="$LFS/tools" \
	--with-sysroot="$LFS" \
	--target="$LFS_TGT" \
	--disable-nls \
	--enable-gprofng=no \
	--disable-werror \
	--enable-new-dtags \
	--enable-default-hash-style=gnu

msg "make / make install"
run make
run make install

msg "done: $LFS/tools/bin/$LFS_TGT-ld"
