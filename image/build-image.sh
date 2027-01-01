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
mkdir -p "$stage"/{bin,sbin,etc/scrab,proc,sys,dev,tmp,root,usr/bin,usr/sbin,opt/silicrab/repo,var/lib/scrab,var/cache/scrab,var/log,var/spool,var/lock,var/lib/misc,run/lock,usr/local/bin,usr/local/sbin,usr/share/silicrab}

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

# TLS trust store: without /etc/ssl/certs every https repository dies with
# `x509: certificate signed by unknown authority`, which is what the live image
# did until now (build-rootfs.sh had the bundle, this path did not).
CA_BUNDLE=${CA_BUNDLE:-/etc/ssl/certs/ca-certificates.crt}
mkdir -p "$stage/etc/ssl/certs"
if [ -r "$CA_BUNDLE" ]; then
    install -m644 "$CA_BUNDLE" "$stage/etc/ssl/certs/ca-certificates.crt"
else
    echo "warning: no CA bundle at $CA_BUNDLE -- https repositories will not verify" >&2
fi

# The C library and TLS stack are built from upstream sources by build-libc.sh
# and unpacked here, so the live image can run binaries linked against glibc
# (`scrab install hello` from a deb/arch repo used to die with "no such file or
# directory", which was the kernel missing /lib64/ld-linux-x86-64.so.2).
LIBC_TARBALL=${LIBC_TARBALL:-$out/silicrab-libc-0.1-x86_64.tar.xz}
SCRAB=$root/bin/scrab bash "$here/libc-package.sh" "$stage" "$LIBC_TARBALL"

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
cat > "$stage/etc/motd" <<'MOTD'

  Silicrab Linux 0.1 "SiC"   --   SiC = Silicon + Carbon

  sx --applets         every command is an applet
  scrab search hello   list the demo packages
  scrab install -y suite
  helloapp             run what scrab installed

  sx console           big-font terminal, F11/F12 zoom
  sync; poweroff       never pull the plug: no journal

MOTD

# demo packages: static ones (they must not depend on the host's libc) plus a
# meta package that exercises dependency solving
mkdir -p "$work/repo"
for r in image/recipes/base-files image/recipes/helloapp image/recipes/suite; do
    "$root/bin/scrab" --root "$work/buildroot" build --outdir "$work/repo" "$root/$r" >/dev/null
done
cp "$work"/repo/*.scb "$stage/opt/silicrab/repo/"
"$root/bin/scrab" --root "$stage" mkrepo "$stage/opt/silicrab/repo" --name official >/dev/null

# The live system gets the distro's own base-files (identity, /etc/passwd,
# /var/log and friends) installed through scrab, so it looks like an installed
# system instead of a heap of unpacked files.
"$root/bin/scrab" --root "$stage" sync >/dev/null 2>&1 || true
"$root/bin/scrab" --root "$stage" install -y base-files >/dev/null

# The installer payload: the installer talks users through an install, and it
# needs the rootfs, the kernel and GRUB's two stages from inside the image.
install -d "$stage/opt/silicrab/install"
INSTALLER=${INSTALLER:-$root/bin/silicrab-install}
if [ -x "$INSTALLER" ]; then
    install -m755 "$INSTALLER" "$stage/sbin/silicrab-install"
    ln -sf silicrab-install "$stage/sbin/install"
    ln -sf ../sbin/silicrab-install "$stage/bin/install"
else
    echo "warning: no $INSTALLER, the image will not offer an installation" >&2
fi
if [ -f "$out/silicrab-rootfs-0.1-x86_64.tar.xz" ]; then
    install -m644 "$out/silicrab-rootfs-0.1-x86_64.tar.xz" "$stage/opt/silicrab/install/rootfs.tar.xz"
else
    echo "warning: no rootfs tarball in $out, installation will be refused" >&2
fi
[ -f "$out/bzImage" ] && install -m644 "$out/bzImage" "$stage/opt/silicrab/install/bzImage"
for f in boot.img core.img; do
    [ -f "$out/$f" ] && install -m644 "$out/$f" "$stage/opt/silicrab/install/$f"
done

[ -f "$root/assets/logo/sic-256.png" ] && install -m644 "$root/assets/logo/sic-256.png" "$stage/usr/share/silicrab/logo.png"

mkdir -p "$out"
( cd "$stage" && find . -print0 | cpio --null -o -H newc --quiet | gzip -9 ) > "$out/silicrab-initramfs.cpio.gz"
echo "wrote $out/silicrab-initramfs.cpio.gz ($(du -h "$out/silicrab-initramfs.cpio.gz" | cut -f1))"
echo "boot it with: $here/run-qemu.sh <path-to-bzImage> $out/silicrab-initramfs.cpio.gz"
