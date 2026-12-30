#!/bin/bash
# tests/e2e.sh -- end-to-end exercise of the Scrab Package Manager.
#
# Everything runs against a throw-away install root (--root), a local signed
# repository served straight off the filesystem (file:// URL), and packages
# built from source by "scrab build".
#
#   ./tests/e2e.sh            # default work dir /tmp/scrab-e2e
#   WORK=/tmp/x ./tests/e2e.sh

set -uo pipefail

PROJ=$(cd "$(dirname "$0")/.." && pwd)
WORK=${WORK:-/tmp/scrab-e2e}
BIN="$PROJ/bin/scrab"
ROOT="$WORK/root"
REPO="$WORK/repo/official"
OUT="$WORK/out"
KEYS="$WORK/keys"

PASS=0
FAIL=0

step() { printf '\n\033[1m=== %s ===\033[0m\n' "$*"; }
scrab() { "$BIN" --root "$ROOT" "$@"; }
ok() { PASS=$((PASS + 1)); printf '  [PASS] %s\n' "$*"; }
bad() { FAIL=$((FAIL + 1)); printf '  [FAIL] %s\n' "$*"; }

check() { # check <description> <command...>
	local desc="$1"
	shift
	if "$@" >/dev/null 2>&1; then ok "$desc"; else bad "$desc"; fi
}

expect_fail() { # expect_fail <description> <command...>
	local desc="$1"
	shift
	if "$@" >/dev/null 2>&1; then bad "$desc (command unexpectedly succeeded)"; else ok "$desc"; fi
}

assert_file() { if [ -e "$1" ]; then ok "$2"; else bad "$2 (missing $1)"; fi; }
assert_no_file() { if [ -e "$1" ]; then bad "$2 (still present: $1)"; else ok "$2"; fi; }

rm -rf "$WORK"
mkdir -p "$ROOT" "$REPO" "$OUT" "$KEYS"

step "1. build the scrab binary"
( cd "$PROJ/scrab" && go build -o "$BIN" . ) || { echo "cannot build scrab"; exit 1; }
ok "go build -> $BIN"
"$BIN" --version

step "2. generate a repository signing key"
"$BIN" keygen --outdir "$KEYS"

step "3. build packages from source (Scrabuild recipes)"
"$BIN" --root "$ROOT" build "$PROJ/recipes/hello" --outdir "$OUT" | tail -4
"$BIN" --root "$ROOT" build "$PROJ/tests/fixtures/libfoo-1.0" --outdir "$OUT" | tail -4
"$BIN" --root "$ROOT" build "$PROJ/tests/fixtures/helloapp" --outdir "$OUT" | tail -4
ls -l "$OUT"

step "4. create the signed repository index (scrab-index)"
cp "$OUT"/*.scb "$REPO"/
"$BIN" --root "$ROOT" mkrepo "$REPO" --name official --sign "$KEYS/scrab.key"
ls -l "$REPO"
head -12 "$REPO/scrab-index"

step "5. configure the repository and trust its key"
scrab repo add official "file://$REPO"
scrab key trust official "$KEYS/scrab.pub"
scrab repo list
cat "$ROOT/etc/scrab/scrab.toml"

step "6. scrab sync (download + verify scrab-index)"
scrab sync
scrab sync

step "7. discover packages"
scrab list --repo
scrab search hello
scrab search editor
scrab info hello

step "8. install hello"
scrab install hello --noconfirm
assert_file "$ROOT/usr/bin/hello" "payload installed to /usr/bin/hello"
"$ROOT/usr/bin/hello"
"$ROOT/usr/bin/hello" --version
scrab list --installed
scrab install hello --noconfirm

step "9. install helloapp -> dependency resolution pulls libfoo"
scrab install helloapp --noconfirm
assert_file "$ROOT/usr/lib/libfoo.so.1.0" "dependency libfoo installed"
ls -l "$ROOT/usr/lib/"
SCRAB_ROOT="$ROOT" "$ROOT/usr/bin/helloapp"
scrab list --installed
scrab info libfoo | tail -3

step "10. file ownership and integrity"
scrab owns /usr/bin/hello
scrab owns /usr/lib/libfoo.so.1
scrab check
scrab verify

step "11. removing a package another one depends on must be refused"
expect_fail "scrab remove libfoo refuses (helloapp needs it)" scrab remove libfoo --noconfirm

step "12. publish an upgrade (libfoo 1.1) and upgrade"
"$BIN" --root "$ROOT" build "$PROJ/tests/fixtures/libfoo-1.1" --outdir "$OUT" | tail -4
cp "$OUT"/libfoo-1.1-1.scb "$REPO"/
"$BIN" --root "$ROOT" mkrepo "$REPO" --name official --sign "$KEYS/scrab.key"
scrab sync
scrab list --upgrades
scrab upgrade --check
scrab upgrade --noconfirm
assert_file "$ROOT/usr/lib/libfoo.so.1.1" "new library file present"
assert_no_file "$ROOT/usr/lib/libfoo.so.1.0" "old library file removed by upgrade"
assert_file "$ROOT/usr/include/foo2.h" "file added by the upgrade"
SCRAB_ROOT="$ROOT" "$ROOT/usr/bin/helloapp"
readlink "$ROOT/usr/lib/libfoo.so.1"

step "13. install straight from a .scb file"
scrab install "$OUT/hello-2.12.2-1.scb" --force --noconfirm | tail -6
scrab info hello | grep -E "Status|Version"

step "14. tampered payload must be rejected"
scrab clean
printf 'corruption' >> "$REPO/hello-2.12.2-1.scb"
expect_fail "install of a corrupted .scb fails on checksum" scrab install hello --force --noconfirm
cp "$OUT"/hello-2.12.2-1.scb "$REPO"/

step "15. tampered index must be rejected"
echo "# evil line" >> "$REPO/scrab-index"
expect_fail "sync rejects an unsigned/tampered scrab-index" scrab sync
"$BIN" --root "$ROOT" mkrepo "$REPO" --name official --sign "$KEYS/scrab.key"
scrab sync

step "16. transactional remove with --cascade"
scrab remove libfoo --noconfirm
scrab remove libfoo --cascade --noconfirm
assert_no_file "$ROOT/usr/bin/helloapp" "helloapp removed via cascade"
scrab list --installed

step "17. package manager packages itself (self-hosting)"
cp "$BIN" "$PROJ/recipes/scrab-bin/scrab"
"$BIN" --root "$ROOT" build "$PROJ/recipes/scrab-bin" --outdir "$OUT" | tail -4
cp "$OUT"/scrab-*-1.scb "$REPO"/
"$BIN" --root "$ROOT" mkrepo "$REPO" --name official --sign "$KEYS/scrab.key"
scrab sync
scrab install scrab --noconfirm
assert_file "$ROOT/usr/bin/scrab" "scrab installed from its own repository"
"$ROOT/usr/bin/scrab" --version
echo "--- config shipped by the package got replaced, re-point it at the local repo:"
scrab repo add official "file://$REPO"
scrab sync
rm -f "$PROJ/recipes/scrab-bin/scrab"

step "18. detect local modification of an installed file"
printf 'tampered\n' >> "$ROOT/usr/bin/hello"
scrab check | head -3
scrab remove hello --noconfirm
assert_no_file "$ROOT/usr/bin/hello" "removed"
ls "$ROOT/usr/bin/" | grep -c scbsave >/dev/null 2>&1 && echo "  (modified copy kept as hello.scbsave)"

step "19. clean the cache"
scrab clean

printf '\n\033[1m=== summary: %d passed, %d failed ===\033[0m\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
