#!/bin/bash
# Build a container rootfs for Silicrab 0.1 "SiC": a real tree with /bin /sbin
# /etc /usr at the top level, so runtimes like Droidspaces accept it as a Linux
# rootfs (the initramfs tarball is a different beast).
#
# Everything inside is our own userland: a static busybox, the static scrab
# binary, and the local `official` repository.  There is no libc yet, so only
# static binaries run; glibc comes with the LFS line.
#
# Usage:
#   ./build-rootfs.sh [outdir]                 # host arch
#   ARCH=arm64 BB=/path/to/arm64/busybox SCRAB=/path/to/arm64/scrab \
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

BB=${BB:-/bin/busybox}
SCRAB=${SCRAB:-$root/bin/scrab}
# scrab used to *build* the demo packages and the index (runs on the build host)
BS=${BUILD_SCRAB:-$root/bin/scrab}
# the demo package: a compiled static C program on x86_64, a shell script where
# we have no cross libc to link against
if [ "$ARCH" = amd64 ]; then
    recipes="image/recipes/helloapp image/recipes/suite"
else
    recipes="image/recipes/helloapp-sh image/recipes/suite-sh"
fi

[ -x "$BB" ]    || { echo "busybox not found: $BB" >&2; exit 1; }
[ -x "$SCRAB" ] || { echo "scrab not found: $SCRAB" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

stage="$work/root"
mkdir -p "$stage"/{bin,sbin,etc/scrab,proc,sys,dev,tmp,run,root,home,usr/bin,usr/sbin,usr/lib,usr/share/silicrab,opt/silicrab/repo,var/lib/scrab,var/cache/scrab,var/log,var/tmp}
chmod 1777 "$stage/tmp"

install -m755 "$BB" "$stage/bin/busybox"

# applet symlinks.  `busybox --list-full` prints the relative path per applet
# (bin/ls, sbin/acpid ...), which populates both /bin and /sbin.  sbin/init and
# bin/busybox are skipped: the first is our own init script, the second is the
# real binary we just installed.
# cross builds cannot execute the target busybox, so the applet list can be
# captured elsewhere (e.g. on the phone) and fed in through APPLETS_FILE
if [ -n "${APPLETS_FILE:-}" ]; then
    applets() { cat "$APPLETS_FILE"; }
else
    applets() { "$BB" --list-full; }
fi
while read -r app; do
    [ -n "$app" ] || continue
    case "$app" in sbin/init|bin/busybox) continue ;; esac
    case "$app" in
        bin/*)      ln -sf busybox "$stage/$app" ;;
        sbin/*)     ln -sf ../bin/busybox "$stage/$app" ;;
        usr/bin/*)  ln -sf ../../../bin/busybox "$stage/$app" ;;
        usr/sbin/*) ln -sf ../../../bin/busybox "$stage/$app" ;;
    esac
done < <(applets)
ln -sf busybox "$stage/bin/sh"
install -m755 "$SCRAB" "$stage/bin/scrab"

# container init.  PID 1 must not exit: a runtime that starts us without a
# controlling terminal would hand `sh` an EOF on stdin, the shell would quit and
# the container would be reported as "failed to boot".  So: bring the tree up,
# attach a login shell to a console if there is one, otherwise idle as PID 1.
cat > "$stage/sbin/init" <<'EOF'
#!/bin/sh
export PATH=/bin:/sbin:/usr/bin:/usr/sbin
export HOME=/root

mkdir -p /run /var/run /tmp /var/log
chmod 1777 /tmp 2>/dev/null

# the runtime normally mounts these, but be self-sufficient if it does not
mountpoint -q /proc 2>/dev/null || mount -t proc proc /proc 2>/dev/null
mountpoint -q /sys  2>/dev/null || mount -t sysfs sysfs /sys 2>/dev/null
if [ ! -c /dev/null ]; then
    mount -t tmpfs tmpfs /dev 2>/dev/null
    mknod -m 666 /dev/null c 1 3 2>/dev/null
    mknod -m 666 /dev/zero c 1 5 2>/dev/null
    mknod -m 666 /dev/console c 5 1 2>/dev/null
fi

[ -r /etc/hostname ] && hostname -F /etc/hostname 2>/dev/null

# pull the official index once, so `scrab search` works on the first login
/bin/scrab sync >/dev/null 2>&1

# stdin is already a terminal: that is the normal case for a container runtime
if [ -t 0 ]; then
    exec /bin/sh -l
fi

# otherwise look for a console to attach to
for tty in /dev/console /dev/tty1 /dev/ttyS0; do
    if [ -c "$tty" ] && ( exec 3<>"$tty" ) 2>/dev/null; then
        exec 3>&-
        exec setsid cttyhack /bin/sh -l <"$tty" >"$tty" 2>&1
        break
    fi
done

# no console: stay alive as PID 1 so the runtime sees a booted container
while :; do
    sleep 3600
done
EOF
chmod 755 "$stage/sbin/init"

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
printf '127.0.0.1\tlocalhost silicrab\n' > "$stage/etc/hosts"
cat > "$stage/etc/passwd" <<'EOF'
root:x:0:0:root:/root:/bin/sh
nobody:x:65534:65534:nobody:/:/bin/false
EOF
cat > "$stage/etc/group" <<'EOF'
root:x:0:
tty:x:5:
disk:x:6:
wheel:x:10:
users:x:999:
nogroup:x:65533:
nobody:x:65534:
EOF
cat > "$stage/etc/profile" <<'EOF'
export PATH=/bin:/sbin:/usr/bin:/usr/sbin
export PS1='silicrab:\w# '
umask 022
EOF
cat > "$stage/etc/motd" <<EOF

  Silicrab Linux 0.1 "SiC"   --  Silicon + Carbon = SiC   ($suffix)

  scrab search hello      list the demo packages
  scrab install -y suite  pull helloapp through the dependency solver
  helloapp                run what scrab just installed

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

[ -f "$root/assets/logo/sic-256.png" ] && install -m644 "$root/assets/logo/sic-256.png" "$stage/usr/share/silicrab/logo.png"

mkdir -p "$out"
pkg="$out/silicrab-rootfs-0.1-$suffix.tar.xz"
tar -C "$stage" --numeric-owner -cJf "$pkg" .
echo "wrote $pkg ($(du -h "$pkg" | cut -f1))"
echo "top level: $(tar -tJf "$pkg" | cut -d/ -f2 | sort -u | tr '\n' ' ')"
