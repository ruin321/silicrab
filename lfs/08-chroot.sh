#!/bin/bash
# lfs/08-chroot.sh -- finish the skeleton (/etc, /dev, /proc ...) and enter the
# new system. Run the stage one more time with --enter only if you already
# prepared the tree.
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "08 chroot preparation"
need_root

LFS=${LFS:-/mnt/silicrab}

msg "directory skeleton"
run mkdir -pv "$LFS"/{etc,var,run,proc,sys,dev,home,root,boot}
run mkdir -pv "$LFS/usr"/{bin,lib,sbin,include,share,src}
run mkdir -pv "$LFS/var"/{log,mail,spool,tmp}
run mkdir -pv "$LFS/tmp" && run chmod 1777 "$LFS/tmp"
run mkdir -pv "$LFS/dev"/{pts,shm}
run ln -sfv /run "$LFS/var/run"
run ln -sfv /tmp "$LFS/var/tmp"

msg "/etc/passwd, group, hosts"
if [ "$LFS_DRY" != 1 ]; then
	cat > "$LFS/etc/passwd" <<'EOF'
root:x:0:0:root:/root:/bin/bash
bin:x:1:1:bin:/dev/null:/bin/false
nobody:x:65534:65534:Unprivileged User:/dev/null:/bin/false
EOF
	cat > "$LFS/etc/group" <<'EOF'
root:x:0:
bin:x:1:
tty:x:5:
disk:x:6:
wheel:x:10:
audio:x:18:
video:x:44:
users:x:999:
nogroup:x:65533:
nobody:x:65534:
EOF
	echo "127.0.0.1 localhost silicrab" > "$LFS/etc/hosts"
	echo "silicrab" > "$LFS/etc/hostname"
	cat > "$LFS/etc/profile" <<'EOF'
export PS1='\u@silicrab:\w\$ '
export PATH=/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin
umask 022
EOF
	cp -v /etc/resolv.conf "$LFS/etc/resolv.conf" 2>/dev/null || true
fi

msg "virtual filesystems"
if [ "$LFS_DRY" = 1 ]; then
	echo "  + mount -v --bind /dev $LFS/dev"
	echo "  + mount -vt devpts devpts -o gid=5,mode=0620 $LFS/dev/pts"
	echo "  + mount -vt proc proc $LFS/proc"
	echo "  + mount -vt sysfs sysfs $LFS/sys"
	echo "  + mount -vt tmpfs tmpfs $LFS/run"
else
	mountpoint -q "$LFS/dev" || mount -v --bind /dev "$LFS/dev"
	mountpoint -q "$LFS/dev/pts" || mount -vt devpts devpts -o gid=5,mode=0620 "$LFS/dev/pts"
	mountpoint -q "$LFS/proc" || mount -vt proc proc "$LFS/proc"
	mountpoint -q "$LFS/sys" || mount -vt sysfs sysfs "$LFS/sys"
	mountpoint -q "$LFS/run" || mount -vt tmpfs tmpfs "$LFS/run"
	if [ -h "$LFS/dev/shm" ]; then mkdir -pv "$LFS$(readlink "$LFS/dev/shm")"; fi
fi

msg "entering the chroot"
if [ "$LFS_DRY" = 1 ]; then
	echo "  + chroot \"\$LFS\" /usr/bin/env -i HOME=/root TERM=\$TERM PATH=/usr/bin:/usr/sbin PS1='\\u@silicrab:\\w\\\$ ' MAKEFLAGS=-j$JOBS /bin/bash --login +h"
	exit 0
fi
exec chroot "$LFS" /usr/bin/env -i \
	HOME=/root \
	TERM="${TERM:-xterm}" \
	PATH=/usr/bin:/usr/sbin \
	PS1='\u@silicrab:\w\$ ' \
	MAKEFLAGS=-j"$JOBS" \
	/bin/bash --login +h
