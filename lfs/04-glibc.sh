#!/bin/bash
# lfs/04-glibc.sh -- the C library. Cross-compiled for $LFS_TGT and installed
# straight into $LFS, because from here on the new system's files are the only
# ones that matter.
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "04 glibc 2.40"
need_root

W=$(work glibc)
cd "$W"
run tar -xf "$(src glibc 2.40 tar.xz)"
cd glibc-2.40

run mkdir build
cd build

msg "configure"
printf 'rootsbindir=/usr/sbin\n' > configparms
run ../configure \
	--prefix=/usr \
	--host="$LFS_TGT" \
	--build="$(../scripts/config.guess)" \
	--enable-kernel=4.19 \
	--with-headers="$LFS/usr/include" \
	--disable-nscd \
	--with-selinux=no \
	libc_cv_slibdir=/usr/lib

msg "make"
run make

msg "make DESTDIR=\$LFS install"
run make DESTDIR="$LFS" install

msg "ldd must not point at the host's loader"
run sed '/RTLDLIST=/s@/usr@@g' -i "$LFS/usr/bin/ldd"

msg "sanity check: does the cross toolchain produce a working binary?"
if [ "$LFS_DRY" != 1 ]; then
	echo 'int main(){return 0;}' > /tmp/lfs-sanity.c
	if PATH="$LFS/tools/bin:$PATH" "$LFS_TGT-gcc" /tmp/lfs-sanity.c -o /tmp/lfs-sanity; then
		echo "  good: the linker found crt1.o, libc.so and the dynamic loader"
	else
		die "sanity check failed -- glibc was not installed where the toolchain expects it"
	fi
	rm -f /tmp/lfs-sanity /tmp/lfs-sanity.c
fi
