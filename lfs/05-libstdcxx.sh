#!/bin/bash
# lfs/05-libstdcxx.sh -- libstdc++ for the target, built from the gcc tree.
# Needs a fresh gcc source tree (we do not reuse stage 2's build dir).
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "05 libstdc++"
need_root

W=$(work gcc-libstdcxx)
cd "$W"
run tar -xf "$(src gcc 14.2.0 tar.xz)"
cd gcc-14.2.0

run mkdir build
cd build

msg "configure"
# pass1's g++ has no libstdc++ yet (--disable-libstdcxx), so autoconf's C++
# probe cannot link a conftest and would silently fall back to the host g++.
# Pin the cross compilers and tell g++ not to link libstdc++ while probing.
export CC="$LFS_TGT-gcc"
export CXX="$LFS_TGT-g++ -nostdlib++"
run env CC="$CC" CXX="$CXX" ../libstdc++-v3/configure \
	--host="$LFS_TGT" \
	--build="$(../config.guess)" \
	--prefix=/usr \
	--disable-multilib \
	--disable-nls \
	--disable-libstdcxx-pch \
	--with-gxx-include-dir="/tools/$LFS_TGT/include/c++/14.2.0"

msg "make"
run make

msg "make DESTDIR=\$LFS install"
run make DESTDIR="$LFS" install

msg "dropping libtool archives -- they hardcode build paths"
run rm -v "$LFS"/usr/lib/lib{stdc++{,exp,fs},supc++}.la
