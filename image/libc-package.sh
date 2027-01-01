#!/bin/bash
# Put the library set built by build-libc.sh into a staging root as a *package*
# instead of a heap of loose files.
#
# Why: the live image and the installable rootfs both need a libc for foreign
# packages (`scrab install hello` used to install happily and then fail with
# "no such file or directory", i.e. no /lib64/ld-linux-x86-64.so.2). Dropping
# the tarball in would fix that but leave the files unmanaged: `scrab list`
# would not know about them and dependency solving could not see them. So the
# tarball is wrapped in an Arch-style payload (.PKGINFO + files), imported by
# scrab into a native .scb, and installed through a normal transaction. The
# Provides in .PKGINFO is what makes `glibc`, `libc6`, `libssl3` resolve to it.
#
# Usage: ./libc-package.sh <staging-root> [tarball]
#   tarball defaults to <root>/image/out/silicrab-libc-0.1-x86_64.tar.xz, and a
#   missing tarball is a warning, not an error (the image stays libc-less).
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
stage=$1
tarball=${2:-$here/out/silicrab-libc-0.1-x86_64.tar.xz}
SCRAB=${SCRAB:-$root/bin/scrab}
VER=${LIBC_PKG_VERSION:-2.39}

if [ -z "${stage:-}" ]; then
    echo "usage: $0 <staging-root> [libc tarball]" >&2
    exit 2
fi
if [ ! -f "$tarball" ]; then
    echo "warning: no $tarball -- not adding a libc package" >&2
    exit 0
fi
[ -x "$SCRAB" ] || { echo "error: $SCRAB not found" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
payload="$work/payload"
mkdir -p "$payload"
tar -C "$payload" -xf "$tarball"

size=$(find "$payload" -type f -printf '%s\n' | awk '{s+=$1} END {print s+0}')
cat > "$payload/.PKGINFO" <<EOF
pkgname = silicrab-libc
pkgbase = silicrab-libc
pkgver = $VER-1
pkgdesc = Silicrab's own C library and TLS stack (glibc + OpenSSL), built from upstream sources
url = https://silicrab.org/
builddate = $(date +%s)
packager = Silicrab build scripts
size = $size
arch = x86_64
license = LGPL-2.1-or-later
license = Apache-2.0
provides = glibc=$VER
provides = glibc
provides = libc6=$VER
provides = libc6
provides = libssl3
provides = libcrypto3
EOF

pkg="$work/silicrab-libc-$VER-1-x86_64.pkg.tar.gz"
tar -C "$payload" -czf "$pkg" .

import_root="$work/import"
echo ":: importing $(basename "$pkg") as a native package"
"$SCRAB" --root "$import_root" import "$pkg" >"$work/import.log" 2>&1 || {
    cat "$work/import.log" >&2
    exit 1
}
scb=$(find "$import_root" -name '*.scb' -type f | head -1)
[ -n "$scb" ] || { echo "error: scrab import produced no .scb" >&2; exit 1; }

echo ":: installing $(basename "$scb") into the staging root"
"$SCRAB" --root "$stage" install -y "$scb" || {
    echo "error: could not install the libc package into $stage" >&2
    exit 1
}
"$SCRAB" --root "$stage" list 2>/dev/null | grep -i 'silicrab-libc' || true
