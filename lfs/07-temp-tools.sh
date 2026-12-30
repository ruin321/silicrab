#!/bin/bash
# lfs/07-temp-tools.sh -- the temporary system: just enough utilities to
# chroot into $LFS and build the real thing. Every one of them is
# cross-compiled for $LFS_TGT and installed into $LFS.
#
# The set is deliberately minimal (utilities bootstrap, not final versions).
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "07 temporary tools"
need_root

# generic: configure with the cross toolchain, make, install into $LFS
build_std() { # build_std <name> <version> <ext> [extra configure args...]
	local name=$1 ver=$2 ext=$3
	shift 3
	local W
	W=$(work "$name")
	cd "$W"
	run tar -xf "$(src "$name" "$ver" "$ext")"
	local tree
	tree=$(ls -d */ | head -1)
	cd "$tree"
	local guess=
	[ -x build-aux/config.guess ] && guess=$(build-aux/config.guess) || \
	{ [ -x config.guess ] && guess=$(./config.guess); }
	run ./configure --prefix=/usr --host="$LFS_TGT" --build="$guess" "$@"
	run make
	run make DESTDIR="$LFS" install
}

m4_build() {
	build_std m4 1.4.19 tar.xz
	# m4's configure needs to be told the tmpdir is fine when cross compiling
	:
}

ncurses_build() {
	local W
	W=$(work ncurses)
	cd "$W"
	run tar -xf "$(src ncurses 6.5 tar.gz)"
	cd ncurses-6.5
	run ./configure --prefix=/usr \
		--mandir=/usr/share/man \
		--with-shared --without-debug --without-normal \
		--with-cxx-shared --enable-pc-files \
		--with-pkg-config-libdir=/usr/lib/pkgconfig
	run make
	run make DESTDIR="$LFS" install
	# ship wide-character libraries under the classic names
	for lib in ncurses form panel menu; do
		run rm -f "$LFS/usr/lib/lib$lib.so"
		emit "$LFS/usr/lib/lib$lib.so" <<< "INPUT(-l${lib}w)"
		run ln -sf "lib${lib}w.a" "$LFS/usr/lib/lib$lib.a"
	done
	run ln -sf "libncursesw.so" "$LFS/usr/lib/libcurses.so"
}

bash_build() {
	local W
	W=$(work bash)
	cd "$W"
	run tar -xf "$(src bash 5.2.32 tar.gz)"
	cd bash-5.2.32
	run ./configure --prefix=/usr --build="$(sh support/config.guess)" \
		--host="$LFS_TGT" --without-bash-malloc
	run make
	run make DESTDIR="$LFS" install
	run ln -sv bash "$LFS/bin/sh"
}

coreutils_build() {
	local W
	W=$(work coreutils)
	cd "$W"
	run tar -xf "$(src coreutils 9.5 tar.xz)"
	cd coreutils-9.5
	run ./configure --prefix=/usr --host="$LFS_TGT" \
		--build="$(build-aux/config.guess)" \
		--enable-install-program=hostname \
		--enable-no-install-program=kill,uptime
	run make
	run make DESTDIR="$LFS" install
	# chroot is an administrative tool: move it to sbin
	run mv -v "$LFS/usr/bin/chroot" "$LFS/usr/sbin"
	run mkdir -pv "$LFS/usr/share/man/man8"
	run mv -v "$LFS/usr/share/man/man1/chroot.1" "$LFS/usr/share/man/man8/chroot.8"
	run sed -i 's/"1"/"8"/' "$LFS/usr/share/man/man8/chroot.8"
}

file_build() {
	local W
	W=$(work file)
	cd "$W"
	run tar -xf "$(src file 5.45 tar.gz)"
	cd file-5.45
	run ./configure --prefix=/usr --host="$LFS_TGT" --build="$(./config.guess)"
	run make
	run make DESTDIR="$LFS" install
}

msg "temporary m4"
m4_build
msg "temporary ncurses"
ncurses_build
msg "temporary bash"
bash_build
msg "temporary coreutils"
coreutils_build
msg "temporary diffutils"
build_std diffutils 3.10 tar.xz
msg "temporary file"
file_build
msg "temporary findutils"
build_std findutils 4.10.0 tar.xz
msg "temporary gawk"
build_std gawk 5.3.0 tar.xz
msg "temporary grep"
build_std grep 3.11 tar.xz
msg "temporary gzip"
build_std gzip 1.13 tar.xz
msg "temporary make"
build_std make 4.4.1 tar.gz
msg "temporary patch"
build_std patch 2.7.6 tar.xz
msg "temporary sed"
build_std sed 4.9 tar.xz
msg "temporary tar"
build_std tar 1.35 tar.xz
msg "temporary xz"
build_std xz 5.6.2 tar.gz --disable-static

msg "temporary system complete -- next: ./lfs/08-chroot.sh"
