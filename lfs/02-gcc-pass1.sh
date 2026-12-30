#!/bin/bash
# lfs/02-gcc-pass1.sh -- the C/C++ cross compiler proper. Built with
# --without-headers/--with-newlib because there is no libc yet; it only has to
# compile a kernel and glibc.
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "02 gcc pass 1"
need_root

W=$(work gcc-pass1)
cd "$W"
run tar -xf "$(src gcc 14.2.0 tar.xz)"
cd gcc-14.2.0

msg "bundling gmp / mpfr / mpc into the gcc tree"
run tar -xf "$(src mpfr 4.2.1 tar.xz)" && run mv mpfr-4.2.1 mpfr
run tar -xf "$(src gmp 6.3.0 tar.xz)" && run mv gmp-6.3.0 gmp
run tar -xf "$(src mpc 1.3.1 tar.gz)" && run mv mpc-1.3.1 mpc

if [ "$(uname -m)" = x86_64 ]; then
	msg "x86_64: let the 64-bit multilib live in /usr/lib instead of /usr/lib64"
	run sed -e '/m64=/s/lib64/lib/' -i.orig gcc/config/i386/t-linux64
fi

run mkdir build
cd build

msg "configure"
run ../configure \
	--target="$LFS_TGT" \
	--prefix="$LFS/tools" \
	--with-glibc-version=2.40 \
	--with-sysroot="$LFS" \
	--with-newlib \
	--without-headers \
	--enable-default-pie \
	--enable-default-ssp \
	--disable-nls \
	--disable-shared \
	--disable-multilib \
	--disable-threads \
	--disable-libatomic \
	--disable-libgomp \
	--disable-libquadmath \
	--disable-libssp \
	--disable-libvtv \
	--disable-libstdcxx \
	--enable-languages=c,c++

msg "make / make install"
run make
run make install

msg "fixing limits.h: gcc pass 1 ships an incomplete copy"
cd ..
if [ "$LFS_DRY" = 1 ]; then
	echo "  + cat gcc/limitx.h gcc/glimits.h gcc/limity.h > \$(dirname \$($LFS_TGT-gcc -print-libgcc-file-name))/include/limits.h"
else
	cat gcc/limitx.h gcc/glimits.h gcc/limity.h > "$(dirname "$(PATH="$LFS/tools/bin:$PATH" "$LFS_TGT-gcc" -print-libgcc-file-name)")/include/limits.h"
fi
msg "done: $LFS/tools/bin/$LFS_TGT-gcc"
