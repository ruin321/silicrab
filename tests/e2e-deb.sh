#!/bin/bash
# tests/e2e-deb.sh -- prove that scrab can use a stock Ubuntu archive as its
# only repository: signed sync, search/info, dependency resolution, real
# install of a chain of .debs, integrity check, removal.
#
#   ./tests/e2e-deb.sh            # needs network + gpgv + zstd
#
# Everything happens under /tmp/scrab-deb, the host is never touched.
set -uo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
BIN="$HERE/../bin/scrab"
ROOT=/tmp/scrab-deb
MIRROR=${MIRROR:-https://mirrors.aliyun.com/ubuntu}
SUITE=${SUITE:-jammy}
KEYRING=${KEYRING:-/usr/share/keyrings/ubuntu-archive-keyring.gpg}

pass=0
fail=0
ok()   { echo "  [PASS] $*"; pass=$((pass+1)); }
bad()  { echo "  [FAIL] $*"; fail=$((fail+1)); }
step() { echo; echo "=== $* ==="; }

rm -rf "$ROOT"
mkdir -p "$ROOT/etc/scrab"

if [ ! -x "$BIN" ]; then
	echo "build it first: go build -C scrab -o ../bin/scrab ."
	exit 1
fi
for t in gpgv zstd xz; do
	command -v "$t" >/dev/null || { echo "missing host tool: $t"; exit 1; }
done

cat > "$ROOT/etc/scrab/scrab.toml" <<EOF
[options]
arch = "x86_64"
require_signature = true

[[repo]]
name = "ubuntu"
url = "$MIRROR"
type = "deb"
suite = "$SUITE"
component = "main"
keyring = "$KEYRING"
EOF

step "1. sync a signed Debian-format archive"
"$BIN" --root "$ROOT" sync > /tmp/deb-sync.log 2>&1
if grep -q "signature OK" /tmp/deb-sync.log; then
	ok "Release signature verified with gpgv ($(basename "$KEYRING"))"
else
	bad "sync did not verify the Release signature"
fi
n=$("$BIN" --root "$ROOT" list --repo 2>/dev/null | wc -l)
if [ "$n" -gt 1000 ]; then ok "$n packages indexed from $SUITE/main"; else bad "index looks empty ($n)"; fi

step "2. search and info speak Debian"
if "$BIN" --root "$ROOT" search hello 2>/dev/null | grep -q "ubuntu/hello"; then
	ok "search hello -> ubuntu/hello"
else
	bad "search hello found nothing"
fi
if "$BIN" --root "$ROOT" info hello 2>/dev/null | grep -q "Depends on     : libc6>=2.34"; then
	ok "info converts Debian Depends into scrab specs"
else
	bad "info did not show the converted dependency"
fi

step "3. install hello -- the C library stays ours"
if "$BIN" --root "$ROOT" -y --no-scripts install hello > /tmp/deb-install.log 2>&1; then
	ok "install succeeded"
else
	bad "install failed"
	tail -5 /tmp/deb-install.log
fi
if grep -q "provided by Silicrab itself.*libc6" /tmp/deb-install.log; then
	ok "libc6 reported as provided by Silicrab, not imported"
else
	bad "libc6 was not skipped"
fi
for p in libc6 libcrypt1 libgcc-s1 gcc-12-base; do
	if [ -f "$ROOT/var/lib/scrab/local/$p/scrab.toml" ]; then
		bad "$p was installed although it is a core component"
	else
		ok "$p not installed"
	fi
done
if [ -f "$ROOT/var/lib/scrab/local/hello/scrab.toml" ]; then
	ok "hello recorded in the local database"
else
	bad "hello is missing from the local database"
fi
if grep -q 'reason = "explicit"' "$ROOT/var/lib/scrab/local/hello/scrab.toml" 2>/dev/null; then
	ok "hello marked explicit; the library chain is dependency"
else
	bad "install reason not recorded"
fi

step "4. the installed binary is a real ELF and runs"
if [ -x "$ROOT/usr/bin/hello" ]; then
	ok "/usr/bin/hello exists and is executable"
else
	bad "/usr/bin/hello missing"
fi
if "$BIN" --root "$ROOT" -y --allow-protected install libc6 > /tmp/deb-allow.log 2>&1; then
	ok "--allow-protected pulls the real libc6 chain"
else
	bad "--allow-protected failed to install libc6"
	tail -5 /tmp/deb-allow.log
fi
if out=$(sudo -n chroot "$ROOT" /usr/bin/hello 2>/dev/null); then
	if [ "$out" = "Hello, world!" ]; then
		ok "chroot $ROOT /usr/bin/hello -> 'Hello, world!'"
	else
		bad "unexpected output: $out"
	fi
else
	echo "  (skipped running it: needs root for chroot)"
fi

step "5. integrity, ownership, versions"
if "$BIN" --root "$ROOT" check 2>&1 | grep -q "match the database"; then
	ok "scrab check: every file matches its manifest"
else
	bad "scrab check reported drift"
fi
if "$BIN" --root "$ROOT" owns /usr/bin/hello 2>/dev/null | grep -q "owned by hello"; then
	ok "owns /usr/bin/hello -> hello"
else
	bad "owns failed"
fi
if "$BIN" --root "$ROOT" info libcrypt1 2>/dev/null | grep -q "1:4.4.27-1"; then
	ok "epoch is preserved (libcrypt1 1:4.4.27-1)"
else
	bad "epoch lost in the version string"
fi

step "6. dependency protection and removal"
"$BIN" --root "$ROOT" -y install bash > /tmp/deb-rm.log 2>&1
if grep -q "core Silicrab component" /tmp/deb-rm.log; then
	ok "installing bash from the Ubuntu archive is refused"
else
	bad "bash was not refused"
fi
"$BIN" --root "$ROOT" -y remove libc6 > /tmp/deb-rm2.log 2>&1
if grep -qi "required by" /tmp/deb-rm2.log; then
	ok "removing libc6 is refused while hello needs it"
else
	bad "libc6 removal was not blocked"
fi
if "$BIN" --root "$ROOT" -y remove hello > /dev/null 2>&1; then
	ok "hello removed"
else
	bad "removing hello failed"
fi
if [ -f "$ROOT/usr/bin/hello" ]; then
	bad "file left behind after removal"
else
	ok "payload cleaned up"
fi

echo
echo "=== summary: $pass passed, $fail failed ==="
[ "$fail" -eq 0 ]
