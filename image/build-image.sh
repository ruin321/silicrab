#!/bin/bash
# Build the Silicrab live image: a gzipped initramfs holding our own userland
# (`sx`, the shell/coreutils/init binary), scrab and a small local repository.
# Boot it with run-qemu.sh.
#
# Requirements on the build host:
#   a built userland (../userland/build.sh), cpio, gzip, gcc/make only if you
#   also want to rebuild the demo packages.
#
# Usage: ./build-image.sh <outdir>
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
out=${1:-$here/out}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

stage="$work/root"
mkdir -p "$stage"/{bin,sbin,etc/scrab,proc,sys,dev,tmp,root,usr/bin,usr/sbin,opt/silicrab/repo,var/lib/scrab,var/cache/scrab,usr/share/silicrab}

SX=${SX:-$root/bin/sx-linux-amd64}
[ -x "$SX" ] || { echo "sx not found: $SX (run userland/build.sh)" >&2; exit 1; }
install -m755 "$SX" "$stage/bin/sx"
install -m755 "$root/bin/scrab" "$stage/bin/scrab"

# /init is `sx init`: mount pseudo filesystems, sync the index, hand the
# console to our shell.  No busybox anywhere.
ln -sf bin/sx "$stage/init"
for app in $("$SX" --applets); do
    case "$app" in
        sh|init) continue ;;
        mount|umount) ln -sf ../bin/sx "$stage/sbin/$app" ;;
        *) ln -sf sx "$stage/bin/$app" ;;
    esac
done
ln -sf sx "$stage/bin/sh"
ln -sf ../bin/sx "$stage/sbin/init"

# package manager config points at the local repo baked into the image
install -m644 "$here/scrab.toml" "$stage/etc/scrab/scrab.toml"

cat > "$stage/etc/os-release" <<'EOF'
NAME="Silicrab Linux"
PRETTY_NAME="Silicrab Linux 0.1 (SiC)"
ID=silicrab
VERSION_ID="0.1"
VERSION="0.1 (SiC)"
HOME_URL="https://silicrab.org/"
EOF
echo silicrab > "$stage/etc/hostname"
printf "export PATH=/bin:/sbin:/usr/bin:/usr/sbin\nexport PS1='silicrab:\\w# '\n" > "$stage/etc/profile"

# demo packages: static ones (the image has no libc, so no shared libs yet) plus
# a meta package that exercises dependency solving
mkdir -p "$work/repo"
for r in image/recipes/helloapp image/recipes/suite; do
    "$root/bin/scrab" --root "$work/buildroot" build --outdir "$work/repo" "$root/$r" >/dev/null
done
cp "$work"/repo/*.scb "$stage/opt/silicrab/repo/"
"$root/bin/scrab" --root "$stage" mkrepo "$stage/opt/silicrab/repo" --name official >/dev/null

[ -f "$root/assets/logo/sic-256.png" ] && install -m644 "$root/assets/logo/sic-256.png" "$stage/usr/share/silicrab/logo.png"

mkdir -p "$out"
( cd "$stage" && find . -print0 | cpio --null -o -H newc --quiet | gzip -9 ) > "$out/silicrab-initramfs.cpio.gz"
echo "wrote $out/silicrab-initramfs.cpio.gz ($(du -h "$out/silicrab-initramfs.cpio.gz" | cut -f1))"
echo "boot it with: $here/run-qemu.sh <path-to-bzImage> $out/silicrab-initramfs.cpio.gz"
