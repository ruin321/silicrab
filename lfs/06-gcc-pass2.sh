#!/bin/bash
# lfs/06-gcc-pass2.sh -- the final cross compiler. Now that glibc and
# libstdc++ exist, gcc can be built shared and with a working libgcc.
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "06 gcc pass 2"
need_root

W=$(work gcc-pass2)
cd "$W"
run tar -xf "$(src gcc 14.2.0 tar.xz)"
cd gcc-14.2.0

run tar -xf "$(src mpfr 4.2.1 tar.xz)" && run mv mpfr-4.2.1 mpfr
run tar -xf "$(src gmp 6.3.0 tar.xz)" && run mv gmp-6.3.0 gmp
run tar -xf "$(src mpc 1.3.1 tar.gz)" && run mv mpc-1.3.1 mpc

run mkdir build
cd build

msg "configure"
run ../configure \
	--prefix=/usr \
	--host="$LFS_TGT" \
	--build="$(../config.guess)" \
	--libdir=/usr/lib \
	--enable-languages=c,c++ \
	--enable-default-pie \
	--enable-default-ssp \
	--disable-multilib \
	--disable-bootstrap \
	--disable-fixincludes \
	--with-system-zlib

msg "make"
run make

msg "make DESTDIR=\$LFS install"
run make DESTDIR="$LFS" install

msg "cpp belongs in /usr/lib, not /usr/bin"
run ln -svr /usr/bin/cpp "$LFS/usr/lib/cpp"

msg "gcc pass 2 again ships a truncated limits.h -- regenerate it"
if [ "$LFS_DRY" = 1 ]; then
	echo "  + cat gcc/limitx.h gcc/glimits.h gcc/limity.h > \$LFS/usr/lib/gcc/\$LFS_TGT/14.2.0/include/limits.h"
else
	cat gcc/limitx.h gcc/glimits.h gcc/limity.h > "$LFS/usr/lib/gcc/$LFS_TGT/14.2.0/include/limits.h"
fi
