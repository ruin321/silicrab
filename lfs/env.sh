#!/bin/bash
# lfs/env.sh -- shared environment for every Silicrab Linux bootstrap stage.
#
# Source it first in each stage script:   . "$(dirname "$0")/env.sh"
#
# Tunables (all overridable from the environment):
#   LFS        install prefix of the new system   (default /mnt/silicrab)
#   LFS_TGT    target triple                     (default <arch>-silicrab-linux-gnu)
#   JOBS       parallel jobs                     (default nproc)
#   SRCDIR     where get-sources.sh put tarballs (default ./sources)
#   LFS_DRY=1  print commands instead of running them

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

export LFS=${LFS:-/mnt/silicrab}
export LFS_TGT=${LFS_TGT:-$(uname -m)-silicrab-linux-gnu}
export JOBS=${JOBS:-$(nproc)}
export MAKEFLAGS="-j$JOBS"
export SRCDIR=${SRCDIR:-$HERE/sources}
export BUILDROOT=${BUILDROOT:-$HERE/work}
export LC_ALL=POSIX
export LFS_DRY=${LFS_DRY:-0}
# stage 5+ must find the cross toolchain before the host's, or autoconf quietly
# falls back to the host compiler (that is how libstdc++ once "failed" here)
export PATH="$LFS/tools/bin:$PATH"

msg() { printf '\n\033[1m:: %s\033[0m\n' "$*"; }
die() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }

need_root() {
	if [ "$(id -u)" -ne 0 ] && [ "$LFS_DRY" != 1 ]; then
		die "this stage must run as root (use LFS_DRY=1 to preview the commands)"
	fi
}

# In dry-run mode, changing directory is a no-op so the rest of each stage can
# be read as a plan without touching the filesystem.
if [ "$LFS_DRY" = 1 ]; then
	cd() { printf '  (cd %s)\n' "$*"; return 0; }
	export -f cd
fi

# run <command...> -- execute, or just echo when LFS_DRY=1
run() {
	if [ "$LFS_DRY" = 1 ]; then
		printf '  + %s\n' "$*"
		return 0
	fi
	"$@"
}

# src <name> <version> <ext> -- absolute path of a verified source tarball
src() {
	local name=$1 ver=$2 ext=$3
	local file="$name-$ver.$ext"
	local path="$SRCDIR/$file"
	[ -f "$path" ] || die "missing $file in $SRCDIR -- run lfs/get-sources.sh first"
	local want
	want=$(awk -v f="$file" '$2 == f { print $1 }' "$HERE/sources.sha256" 2>/dev/null)
	if [ -n "$want" ]; then
		if ! printf '%s  %s\n' "$want" "$path" | sha256sum -c --status -; then
			die "checksum mismatch for $file (expected $want)"
		fi
	else
		printf 'warning: no recorded sha256 for %s, skipping verification\n' "$file" >&2
	fi
	printf '%s' "$path"
}

# unpack <tarball> <workdir> -- extract a tarball inside workdir, echo the tree
unpack() {
	local tarball=$1 workdir=$2
	if [ "$LFS_DRY" = 1 ]; then
		printf '  + mkdir -p %s && tar -xf %s -C %s\n' "$workdir" "$tarball" "$workdir" >&2
	else
		mkdir -p "$workdir"
		tar -xf "$tarball" -C "$workdir"
	fi
	local base
	base=$(basename "$tarball")
	base=${base%.tar.*}
	printf '%s' "$workdir/$base"
}

# make a fresh scratch build directory: work <stage>
work() {
	local dir="$BUILDROOT/$1"
	if [ "$LFS_DRY" = 1 ]; then
		printf '  + rm -rf %s\n  + mkdir -p %s\n' "$dir" "$dir" >&2
	else
		rm -rf "$dir"
		mkdir -p "$dir"
	fi
	printf '%s' "$dir"
}

# emit <path> -- write stdin to path (creating parents), or just report it
# when LFS_DRY=1. Use this instead of a bare "> $LFS/..." redirect, which
# cannot work in dry-run mode because nothing has actually been created.
emit() {
	local p=$1
	if [ "$LFS_DRY" = 1 ]; then
		printf '  + write %s (%s bytes)\n' "$p" "$(wc -c)"
		return 0
	fi
	mkdir -p "$(dirname "$p")"
	cat > "$p"
}

banner() {
	printf '\n============================================================\n'
	printf '  Silicrab Linux -- %s\n' "$*"
	printf '  LFS=%s\n  TGT=%s  jobs=%s\n' "$LFS" "$LFS_TGT" "$JOBS"
	printf '============================================================\n'
}
