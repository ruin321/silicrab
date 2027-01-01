#!/bin/bash
# Build the C library and the TLS stack Silicrab ships: glibc and OpenSSL,
# compiled from upstream sources against our own kernel UAPI headers.
#
# Why this exists: 0.1 shipped no libc at all, so `scrab install hello` (a
# Ubuntu glibc binary) installed fine and then died with
#   sh: fork/exec /usr/bin/hello: no such file or directory
# which is the kernel saying "the ELF interpreter is missing".  Taking Ubuntu's
# libc6 with --allow-protected works but is exactly the thing this distribution
# is not supposed to do, so the loader and the libraries are built here and
# shipped in the image / rootfs.
#
# The host compiler is used as a bootstrap toolchain (same idea as LFS pass 1);
# what lands in the image is our own glibc build, not the host's.
#
# Usage: ./build-libc.sh [outdir]
#   produces <outdir>/silicrab-libc-0.1-<arch>.tar.xz
# Environment:
#   ARCH      x86_64 (default) or aarch64 (needs a cross toolchain on PATH)
#   WORK      scratch dir, default /opt/sb (needs ~3 GiB)
#   GLIBC_V OPENSSL_V  version overrides
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
out=${1:-$here/out}
ARCH=${ARCH:-x86_64}
WORK=${WORK:-/opt/sb}
GLIBC_V=${GLIBC_V:-2.39}
OPENSSL_V=${OPENSSL_V:-3.0.15}
KERNEL_V=${KERNEL_V:-6.6}

tarball_out="$out/silicrab-libc-0.1-$ARCH.tar.xz"
# The build takes a while, so an existing tarball is reused (REBUILD=1 forces a
# fresh one). CI caches it across runs; a local run reuses it after the first.
if [ -f "$tarball_out" ] && [ "${REBUILD:-0}" != "1" ]; then
    echo ":: reusing $(basename "$tarball_out") (REBUILD=1 to rebuild)"
    exit 0
fi

mkdir -p "$out" "$WORK/src"

# ---- sources -------------------------------------------------------------
fetch() {
    local name=$1 url=$2
    [ -f "$WORK/src/$name" ] && return 0
    echo ":: fetching $name"
    curl -fsSL -o "$WORK/src/$name" "$url" || {
        echo "error: could not download $url" >&2
        return 1
    }
}

fetch "glibc-$GLIBC_V.tar.xz"     "https://ftp.gnu.org/gnu/glibc/glibc-$GLIBC_V.tar.xz"
fetch "linux-$KERNEL_V.tar.xz"    "https://cdn.kernel.org/pub/linux/kernel/v${KERNEL_V%%.*}.x/linux-$KERNEL_V.tar.xz"
fetch "openssl-$OPENSSL_V.tar.gz" "https://www.openssl.org/source/openssl-$OPENSSL_V.tar.gz"

stage="$WORK/stage-$ARCH"
rm -rf "$stage"
mkdir -p "$stage"

# ---- kernel UAPI headers -------------------------------------------------
# glibc is configured against these, so the libc only knows the system calls
# the kernel we ship actually has.
if [ ! -d "$WORK/linux-$KERNEL_V" ]; then
    tar -C "$WORK" -xf "$WORK/src/linux-$KERNEL_V.tar.xz"
fi
echo ":: installing kernel UAPI headers for $ARCH"
make -C "$WORK/linux-$KERNEL_V" ARCH="$ARCH" INSTALL_HDR_PATH="$stage/usr" headers_install >/dev/null

# ---- glibc ---------------------------------------------------------------
cross=""
if [ "$ARCH" != "$(uname -m)" ]; then
    case "$ARCH" in
        aarch64) cross=aarch64-linux-gnu- ;;
        *) echo "error: no cross prefix known for $ARCH" >&2; exit 1 ;;
    esac
fi

srcdir="$WORK/glibc-$GLIBC_V"
build="$WORK/glibc-build-$ARCH"
[ -d "$srcdir" ] || tar -C "$WORK" -xf "$WORK/src/glibc-$GLIBC_V.tar.xz"
rm -rf "$build"; mkdir -p "$build"
echo ":: configuring glibc $GLIBC_V for $ARCH"
(
    cd "$build"
    CC="${cross}gcc" CXX="${cross}g++" \
    ../glibc-$GLIBC_V/configure \
        --prefix=/usr \
        --libdir=/usr/lib \
        --enable-kernel=4.19 \
        --with-headers="$stage/usr/include" \
        --disable-werror \
        --disable-profile \
        --without-selinux \
        >"$WORK/glibc-configure.log" 2>&1
)
echo ":: building glibc (this takes a while)"
make -C "$build" -j"$(nproc)" >"$WORK/glibc-build.log" 2>&1
make -C "$build" install DESTDIR="$stage" >"$WORK/glibc-install.log" 2>&1

# ---- OpenSSL -------------------------------------------------------------
if [ ! -d "$WORK/openssl-$OPENSSL_V" ]; then
    tar -C "$WORK" -xf "$WORK/src/openssl-$OPENSSL_V.tar.gz"
fi
case "$ARCH" in
    x86_64)  ossl_target=linux-x86_64 ;;
    aarch64) ossl_target=linux-aarch64 ;;
    *) echo "error: no OpenSSL target for $ARCH" >&2; exit 1 ;;
esac
echo ":: building OpenSSL $OPENSSL_V for $ARCH"
(
    cd "$WORK/openssl-$OPENSSL_V"
    [ -f Makefile ] && make clean >/dev/null 2>&1 || true
    ./Configure "$ossl_target" \
        --prefix=/usr \
        --openssldir=/etc/ssl \
        --libdir=lib \
        shared \
        no-tests \
        >"$WORK/openssl-configure.log" 2>&1
    make -j"$(nproc)" >"$WORK/openssl-build.log" 2>&1
    make install_sw DESTDIR="$stage" >"$WORK/openssl-install.log" 2>&1
)

# ---- trim and pack -------------------------------------------------------
# Static archives, the test-build leftovers and the openssl docs are dead
# weight in a live image: roughtly 200 MiB of the stage.
rm -rf "$stage"/usr/lib/*.a "$stage"/usr/lib/audit "$stage"/usr/lib/gconv/gconv-modules.d \
       "$stage"/usr/share/man "$stage"/usr/share/doc "$stage"/usr/share/info \
       "$stage"/usr/lib/engines-3 "$stage"/usr/lib/ossl-modules "$stage"/usr/lib/pkgconfig
# Headers and the locale sources are for building, and 0.1 has no compiler
# (gcc/binutils are protected core components), so they would only make the
# live image 30 MiB bigger. /usr/lib/gconv stays: without it iconv and file name
# handling cannot leave UTF-8.
rm -rf "$stage"/usr/include "$stage"/usr/share/i18n "$stage"/usr/share/locale
# ldconfig has no job here (no cache) but the tool is useful, and makedb is not.
keep="$stage/usr/bin"
for f in "$keep"/*; do
    case "$(basename "$f")" in
        ldconfig|ldd|locale|locale-gen|iconv|sotruss|mtrace|pldd|pcprofiledump|gencat|getconf|getent|tzselect|zdump|zic) ;;
        *) rm -f "$f" ;;
    esac
done

tarball="$tarball_out"
echo ":: packing $tarball"
tar -C "$stage" --owner=0 --group=0 -cJf "$tarball" .
ls -l "$tarball"
echo ":: done: $(du -sh "$stage" | cut -f1) staged, $(du -h "$tarball" | cut -f1) packed"
