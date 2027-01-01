#!/bin/bash
# Build a container rootfs for Silicrab 0.1 "SiC": a real tree with /bin /sbin
# /etc /usr at the top level, so runtimes like Droidspaces accept it as a Linux
# rootfs (the initramfs tarball is a different beast).
#
# Everything inside is our own userland: `sx` (our shell + coreutils + init, one
# static Go binary), the static scrab binary, and the local `official`
# repository.  No busybox: every /bin command is an sx applet.  There is no
# libc yet, so only static binaries run; glibc comes with the LFS line.
#
# Usage:
#   ./build-rootfs.sh [outdir]                 # host arch
#   ARCH=arm64 SX=/path/to/sx-linux-arm64 SCRAB=/path/to/arm64/scrab \
#       ./build-rootfs.sh [outdir]             # cross: e.g. for an ARM phone
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
out=${1:-$here/out}

ARCH=${ARCH:-amd64}
case "$ARCH" in
amd64)  scrab_arch=x86_64;  suffix=x86_64 ;;
arm64)  scrab_arch=aarch64; suffix=aarch64 ;;
*)      scrab_arch=$ARCH;  suffix=$ARCH ;;
esac

SX=${SX:-$root/bin/sx-linux-amd64}
SCRAB=${SCRAB:-$root/bin/scrab}
# scrab used to *build* the demo packages and the index (runs on the build host)
BS=${BUILD_SCRAB:-$root/bin/scrab}
# the demo package: a compiled static C program on x86_64, a shell script where
# we have no cross libc to link against
if [ "$ARCH" = amd64 ]; then
    recipes="image/recipes/base-files image/recipes/helloapp image/recipes/suite"
else
    recipes="image/recipes/base-files image/recipes/helloapp-sh image/recipes/suite-sh"
fi

[ -x "$SX" ]    || { echo "sx not found: $SX (run userland/build.sh)" >&2; exit 1; }
[ -x "$SCRAB" ] || { echo "scrab not found: $SCRAB" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

stage="$work/root"
mkdir -p "$stage"/{bin,sbin,etc/scrab,proc,sys,dev,tmp,run,root,home,usr/bin,usr/sbin,usr/lib,usr/share/silicrab,opt/silicrab/repo,var/lib/scrab,var/cache/scrab,var/log,var/tmp}
chmod 1777 "$stage/tmp"

install -m755 "$SX" "$stage/bin/sx"

# every command in /bin is an applet of our own sx binary; asking the build
# host's sx for the list keeps the tree in sync with the code
applets() {
    if [ -n "${APPLETS_FILE:-}" ]; then cat "$APPLETS_FILE"; else "$root/bin/sx-linux-amd64" --applets | tr ' ' '\n'; fi
}
while read -r app; do
    [ -n "$app" ] || continue
    case "$app" in
        sh|init) continue ;;   # handled by hand below
        mount|umount)
            ln -sf ../bin/sx "$stage/sbin/$app" ;;
        *)
            ln -sf sx "$stage/bin/$app" ;;
    esac
done < <(applets)
ln -sf sx "$stage/bin/sh"
ln -sf ../bin/sx "$stage/sbin/init"
install -m755 "$SCRAB" "$stage/bin/scrab"

# TLS needs a trust store.  A rootfs without /etc/ssl/certs makes every https
# repository fail with `x509: certificate signed by unknown authority`, so the
# CA bundle comes along; CA_CERT_PATH lets a build host point at another copy.
CA_BUNDLE=${CA_BUNDLE:-/etc/ssl/certs/ca-certificates.crt}
mkdir -p "$stage/etc/ssl/certs"
if [ -r "$CA_BUNDLE" ]; then
    install -m644 "$CA_BUNDLE" "$stage/etc/ssl/certs/ca-certificates.crt"
else
    echo "warning: no CA bundle at $CA_BUNDLE -- https repositories will not verify" >&2
fi
# Debian/Ubuntu refugees expect these two to point at the bundle as well
ln -sf /etc/ssl/certs/ca-certificates.crt "$stage/etc/ssl/certs/ca-certificates.crt.1" 2>/dev/null || true
rm -f "$stage/etc/ssl/certs/ca-certificates.crt.1"

# PID 1 is `sx init` itself (/sbin/init -> ../bin/sx): it mounts /proc, /sys,
# /dev, sets the hostname, runs `scrab sync`, attaches a login shell to the
# console, and idles instead of exiting when no console exists (a runtime that
# boots us without a controlling terminal would otherwise tear the container
# down with "failed to boot").

cat > "$stage/etc/os-release" <<EOF
NAME="Silicrab Linux"
PRETTY_NAME="Silicrab Linux 0.1 (SiC, $suffix)"
ID=silicrab
VERSION_ID="0.1"
VERSION="0.1 (SiC)"
HOME_URL="https://silicrab.org/"
EOF
cp "$stage/etc/os-release" "$stage/usr/lib/os-release"
echo silicrab > "$stage/etc/hostname"
# Container runtimes (Droidspaces included) hand the container a resolver by
# bind-mounting their own file over /etc/resolv.conf. That mount needs an
# existing target: without this file DNS silently does not work at all inside
# the box, which looks like `lookup mirrors.aliyun.com: connection refused`.
printf 'nameserver 1.1.1.1\nnameserver 8.8.8.8\n' > "$stage/etc/resolv.conf"
printf '127.0.0.1\tlocalhost silicrab\n' > "$stage/etc/hosts"
# Self-built glibc + OpenSSL (see build-libc.sh).  Without this the rootfs can
# install distro packages but not run them: the ELF interpreter is missing.
LIBC_TARBALL=${LIBC_TARBALL:-$out/silicrab-libc-0.1-$suffix.tar.xz}
SCRAB=$BS bash "$here/libc-package.sh" "$stage" "$LIBC_TARBALL"

# The Debian default accounts are part of the rootfs on purpose: a foreign
# package's postinst (base-files, cron, exim, ...) does `chown root:mail` or
# `chown man:man` and fails outright when the name is missing here.
cat > "$stage/etc/passwd" <<'EOF'
root:x:0:0:root:/root:/bin/sh
daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin
bin:x:2:2:bin:/bin:/usr/sbin/nologin
sys:x:3:3:sys:/dev:/usr/sbin/nologin
sync:x:4:65534:sync:/bin:/bin/sync
games:x:5:60:games:/usr/games:/usr/sbin/nologin
man:x:6:12:man:/var/cache/man:/usr/sbin/nologin
lp:x:7:7:lp:/var/spool/lpd:/usr/sbin/nologin
mail:x:8:8:mail:/var/mail:/usr/sbin/nologin
news:x:9:9:news:/var/spool/news:/usr/sbin/nologin
uucp:x:10:10:uucp:/var/spool/uucp:/usr/sbin/nologin
proxy:x:13:13:proxy:/bin:/usr/sbin/nologin
www-data:x:33:33:www-data:/var/www:/usr/sbin/nologin
backup:x:34:34:backup:/var/backups:/usr/sbin/nologin
list:x:38:38:Mailing List Manager:/var/list:/usr/sbin/nologin
irc:x:39:39:ircd:/run/ircd:/usr/sbin/nologin
gnats:x:41:41:Gnats Bug-Reporting System (admin):/var/lib/gnats:/usr/sbin/nologin
nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin
EOF
cat > "$stage/etc/group" <<'EOF'
root:x:0:
daemon:x:1:
bin:x:2:
sys:x:3:
adm:x:4:
tty:x:5:
disk:x:6:
lp:x:7:
mail:x:8:
news:x:9:
uucp:x:10:
man:x:12:
proxy:x:13:
kmem:x:15:
dialout:x:20:
fax:x:21:
voice:x:22:
cdrom:x:24:
floppy:x:25:
tape:x:26:
sudo:x:27:
audio:x:29:
dip:x:30:
www-data:x:33:
backup:x:34:
operator:x:37:
list:x:38:
irc:x:39:
src:x:40:
gnats:x:41:
shadow:x:42:
utmp:x:43:
video:x:44:
sasl:x:45:
plugdev:x:46:
staff:x:50:
games:x:60:
users:x:100:
nogroup:x:65534:
EOF
cat > "$stage/etc/profile" <<'EOF'
export PATH=/bin:/sbin:/usr/bin:/usr/sbin
export PS1='silicrab:\w\$ '
umask 022
EOF
cat > "$stage/etc/motd" <<EOF

  Silicrab Linux 0.1 "SiC"   --  Silicon + Carbon = SiC   ($suffix)


  Silicrab Linux 0.1 "SiC"   --   SiC = Silicon + Carbon

  sx --applets         every command is an applet
  scrab search hello   list the demo packages
  scrab install -y suite
  helloapp             run what scrab installed

  sx console           big-font terminal, F11/F12 zoom
  sync; poweroff       never pull the plug: no journal

EOF

# local repository, built from the recipes for this arch
mkdir -p "$work/repo"
for r in $recipes; do
    "$BS" --root "$work/buildroot" build --outdir "$work/repo" "$root/$r" >/dev/null
done
cp "$work"/repo/*.scb "$stage/opt/silicrab/repo/"
"$BS" --root "$stage" mkrepo "$stage/opt/silicrab/repo" --name official >/dev/null

cat > "$stage/etc/scrab/scrab.toml" <<EOF
[options]
arch = "$scrab_arch"
require_signature = false

[[repo]]
name = "official"
url = "file:///opt/silicrab/repo"
EOF

# the installed system carries the distro's base-files (identity, /etc/passwd,
# /var/log): packages installed later write logs and look users up
"$BS" --root "$stage" sync >/dev/null 2>&1 || true
"$BS" --root "$stage" install -y base-files >/dev/null 2>&1 || true

[ -f "$root/assets/logo/sic-256.png" ] && install -m644 "$root/assets/logo/sic-256.png" "$stage/usr/share/silicrab/logo.png"

mkdir -p "$out"
pkg="$out/silicrab-rootfs-0.1-$suffix.tar.xz"
tar -C "$stage" --numeric-owner --owner=root --group=root -cJf "$pkg" .
echo "wrote $pkg ($(du -h "$pkg" | cut -f1))"
echo "top level: $(tar -tJf "$pkg" | cut -d/ -f2 | sort -u | tr '\n' ' ')"
