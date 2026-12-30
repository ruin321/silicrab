#!/bin/bash
# lfs/00-preflight.sh -- verify the host can actually build a system, then lay
# out the target directory tree.
#
#   sudo LFS=/mnt/silicrab ./lfs/00-preflight.sh
set -euo pipefail
. "$(dirname "$0")/env.sh"

banner "00 preflight"
need_root

msg "host tool check"
missing=()
for t in bash bison gcc g++ make gawk makeinfo perl python3 tar xz wget curl \
	ld as patch sed grep find; do
	command -v "$t" >/dev/null 2>&1 || missing+=("$t")
done
# the host needs a C++ compiler capable of building GCC 14
if ! g++ -dumpversion >/dev/null 2>&1; then missing+=("g++"); fi
if [ ${#missing[@]} -gt 0 ]; then
	printf 'missing host tools: %s\n' "${missing[*]}"
	if [ "$LFS_DRY" = 1 ]; then
		echo "  (dry run: continuing anyway)"
	else
		die "install them first (on Debian/Ubuntu: apt install build-essential bison gawk texinfo)"
	fi
fi
echo "  host tools: ok"

msg "disk space"
avail=$(df -Pk "$(dirname "$LFS")" | awk 'NR==2 {print $4}')
need=$((6 * 1024 * 1024)) # 6 GiB
if [ "$avail" -lt "$need" ] && [ "$LFS_DRY" != 1 ]; then
	die "need at least 6 GiB free under $(dirname "$LFS"), have $((avail / 1024)) MiB"
fi
echo "  $(dirname "$LFS"): $((avail / 1024)) MiB free"

msg "laying out \$LFS = $LFS"
run mkdir -pv "$LFS"/{etc,var,usr/{bin,lib,lib64,sbin,include,share,src,local/{bin,sbin}},tools,src,run,proc,sys,dev,boot,home,root,tmp}
run mkdir -pv "$LFS/var"/{log,mail,spool}
run chmod -v 1777 "$LFS/tmp"
run ln -sfv usr/lib "$LFS/lib"
run ln -sfv usr/bin "$LFS/bin"
run ln -sfv usr/sbin "$LFS/sbin"
run ln -sfv usr/lib "$LFS/lib64"
run chown -v root:root "$LFS"

my_lfs_user=silicrab
if [ "$LFS_DRY" != 1 ] && ! getent group "$my_lfs_user" >/dev/null; then
	groupadd "$my_lfs_user"
	useradd -s /bin/bash -g "$my_lfs_user" -m -k /dev/null "$my_lfs_user"
fi
if [ "$LFS_DRY" != 1 ]; then
	chown -v "$my_lfs_user" "$LFS"/{usr/{,local/}{,s}bin/,usr/lib} "$LFS"/{usr,var,etc,tools,src,boot,home,root} 2>/dev/null || true
	[ -d "$LFS/src" ] && chmod -v a+wt "$LFS/src"
fi

msg "sources"
if [ ! -f "$HERE/sources.sha256" ]; then
	printf "warning: sources.sha256 is missing, run lfs/get-sources.sh\n"
else
	n=$(wc -l < "$HERE/sources.sha256")
	echo "  $n tarballs with recorded sha256 in $SRCDIR"
fi

msg "next: ./lfs/01-binutils-pass1.sh"
