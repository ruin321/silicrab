#!/bin/bash
# lfs/get-sources.sh -- download every tarball in sources.list and record the
# real sha256 into sources.sha256. Run this once, on any machine with network.
#
#   ./get-sources.sh              # into ./sources
#   SRCDIR=/data/src ./get-sources.sh
#
# GNU/kernel.org rate-limit aggressively, so each URL is tried through mirrors
# first (Aliyun, TUNA) and then the origin. Safe to re-run: complete files are
# skipped, only gaps are fetched again.
set -uo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
SRCDIR=${SRCDIR:-$HERE/sources}
LIST="$HERE/sources.list"
SUM="$HERE/sources.sha256"

mkdir -p "$SRCDIR"
: > "$SUM.tmp"

# candidate mirrors for a given origin URL
candidates() {
	local url=$1
	case "$url" in
	https://ftp.gnu.org/gnu/*)
		local tail=${url#https://ftp.gnu.org/gnu/}
		echo "https://mirrors.aliyun.com/gnu/$tail"
		echo "https://mirrors.tuna.tsinghua.edu.cn/gnu/$tail"
		echo "https://mirrors.ustc.edu.cn/gnu/$tail"
		echo "$url"
		;;
	https://www.kernel.org/pub/linux/kernel/*)
		local tail=${url#https://www.kernel.org/pub/linux/kernel/}
		echo "https://mirrors.aliyun.com/linux-kernel/$tail"
		echo "https://mirrors.ustc.edu.cn/linux-kernel/$tail"
		echo "$url"
		;;
	*) echo "$url" ;;
	esac
}

fetch_one() { # fetch_one <url> <dest>
	local url=$1 dest=$2 cand
	while read -r cand; do
		[ -z "$cand" ] && continue
		printf '   try %s\n' "$cand"
		if curl -fsSL --retry 3 --retry-delay 2 --retry-all-errors \
			--connect-timeout 20 --max-time 900 -C - -o "$dest.part" "$cand"; then
			mv "$dest.part" "$dest"
			return 0
		fi
		# a partial file from a dead mirror is useless on the next try
		rm -f "$dest.part"
	done < <(candidates "$url")
	return 1
}

ok=0
bad=0
missing=()

while read -r name ver url; do
	case "$name" in ''|'#'*) continue ;; esac
	file=$(basename "$url")
	dest="$SRCDIR/$file"

	if [ -s "$dest" ]; then
		printf ':: cached      %s\n' "$file"
	else
		printf ':: downloading %s\n' "$file"
		if ! fetch_one "$url" "$dest"; then
			printf '!! failed: %s\n' "$url" >&2
			missing+=("$file")
			bad=$((bad + 1))
			continue
		fi
	fi
	printf '%s  %s\n' "$(sha256sum "$dest" | cut -d' ' -f1)" "$file" >> "$SUM.tmp"
	ok=$((ok + 1))
done < "$LIST"

mv "$SUM.tmp" "$SUM"
echo
echo "=== $ok ok, $bad failed ==="
if [ "$bad" -gt 0 ]; then
	printf 'still missing: %s\n' "${missing[*]}"
	echo "re-run this script to retry them"
	exit 1
fi
echo "wrote $SUM"
cat "$SUM"
