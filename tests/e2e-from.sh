#!/usr/bin/env bash
# e2e-from.sh -- several sources, each with its own name, and `--from <source>`.
#
# Needs a synced Debian/Ubuntu archive. If tests/e2e-deb.sh has run, its index is
# reused (/tmp/scrab-deb or /tmp/prot2); otherwise this test downloads nothing and
# skips with a clear message.

set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
SC="$root/bin/scrab"
work=/tmp/scrab-from
rm -rf "$work"; mkdir -p "$work/root/etc" "$work/root/var/lib/scrab"
log=$work/logs; mkdir -p "$log"

pass=0 fail=0
ok()  { pass=$((pass+1)); printf '  ok   %s\n' "$1"; }
bad() { fail=$((fail+1)); printf '  FAIL %s\n' "$1"; }
has() { if grep -q "$2" "$3" 2>/dev/null; then ok "$1"; else bad "$1"; fi; }

src=""
for cand in /tmp/scrab-deb /tmp/prot2 /tmp/prot; do
	[ -f "$cand/var/lib/scrab/sync/ubuntu/scrab-index" ] && src=$cand
done
if [ -z "$src" ]; then
	echo "no synced ubuntu index found -- run tests/e2e-deb.sh first"
	exit 0
fi
cp -r "$src/etc/scrab" "$work/root/etc/" 2>/dev/null
mkdir -p "$work/root/var/lib/scrab"
cp -r "$src/var/lib/scrab/sync" "$work/root/var/lib/scrab/"
R="--root $work/root"

echo "== 1. sources have names and a type"
"$SC" $R repo list >"$log/list.log" 2>&1
has "repo list shows the source name" "ubuntu" "$log/list.log"
has "repo list shows the archive type" "deb" "$log/list.log"
has "repo list shows suite/component" "jammy/main" "$log/list.log"

echo "== 2. duplicate names are refused"
"$SC" $R repo add ubuntu https://example.invalid/deb >"$log/dup.log" 2>&1
has "adding a second source with the same name is refused" "already exists" "$log/dup.log"

echo "== 3. a second source can live next to it"
# a plain .scb repository on disk, signed the same way as any other
if [ -d /tmp/scrab-e2e/repo/official ]; then
	"$SC" $R repo add localbuild "file:///tmp/scrab-e2e/repo/official" >"$log/add2.log" 2>&1
	"$SC" $R sync >"$log/sync2.log" 2>&1
	"$SC" $R repo list >"$log/list2.log" 2>&1
	has "two sources listed side by side" "localbuild" "$log/list2.log"
	if [ "$(grep -c 'ubuntu' "$log/list2.log")" -ge 1 ]; then ok "the deb source survived"; else bad "the deb source vanished"; fi
else
	echo "  -- no /tmp/scrab-e2e/repo/official, skipping the second-source case"
fi

echo "== 4. --from pins the install to one source"
"$SC" $R -y --no-scripts --from ubuntu install hello >"$log/from.log" 2>&1
has "--from prints which source is pinned" 'source pinned to "ubuntu"' "$log/from.log"
has "hello came from ubuntu" "from ubuntu" "$log/from.log"
has "hello installed" "transaction finished" "$log/from.log"
if [ -f "$work/root/usr/bin/hello" ]; then ok "payload landed in the root"; else bad "payload missing"; fi

echo "== 5. core components stay skipped under --from"
if ! "$SC" $R -y install libc6 >"$log/prot.log" 2>&1; then ok "explicit libc6 still refused"; else bad "libc6 was installed"; fi
has "refusal names the core-component rule" "core Silicrab component" "$log/prot.log"

echo "== 6. unknown or wrong source gives a usable error"
"$SC" $R -y --from debian install hello >"$log/nosuch.log" 2>&1
has "unknown source lists what exists" "no such source" "$log/nosuch.log"
has "the known names are printed" "ubuntu" "$log/nosuch.log"
"$SC" $R -y --from ubuntu install definitely-not-a-package >"$log/missing.log" 2>&1
has "package absent from the pinned source fails loudly" "not found" "$log/missing.log"

echo
echo "passed $pass, failed $fail"
[ "$fail" -eq 0 ]
