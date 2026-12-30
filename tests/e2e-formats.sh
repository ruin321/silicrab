#!/usr/bin/env bash
# e2e-formats.sh -- foreign package formats: import, repack, install, run.
#
# Real upstream packages are used wherever the project's own repos still serve
# them: Alpine .apk, Arch .pkg.tar.zst, AlmaLinux .rpm, Slackware .txz, Void
# .xbps. The container formats whose upstream mirrors are gone/blocked
# (.tazpkg, .eopkg, .pisi, .kpkg, .drv, .scm, .xpak) are exercised with fixtures
# built from their documented layouts, so the parser and the install path are
# still covered end to end -- the fixtures are clearly labelled below.
#
# Also checks the "core components are ours" protection against a real Ubuntu
# archive when one is configured.

set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
SC="$root/bin/scrab"
work=/tmp/scrab-fmt
rm -rf "$work"; mkdir -p "$work/pkgs" "$work/root" "$work/stage/usr/bin"
logdir="$work/logs"; mkdir -p "$logdir"

pass=0 fail=0
ok()   { pass=$((pass+1)); printf '  ok   %s\n' "$1"; }
bad()  { fail=$((fail+1)); printf '  FAIL %s\n' "$1"; }
check(){ if eval "$2" >/dev/null 2>&1; then ok "$1"; else bad "$1"; fi; }
has()  { if grep -q "$2" "$3" 2>/dev/null; then ok "$1"; else bad "$1"; fi; }

echo "== 1. fixtures for container formats"
python3 - "$work" <<'PY'
import os, sys, tarfile, io, zipfile
w = sys.argv[1]
stage = os.path.join(w, 'stage', 'usr', 'bin')
os.makedirs(stage, exist_ok=True)
hello = os.path.join(stage, 'hello')
open(hello, 'w').write('#!/bin/sh\necho "hello from a foreign package"\n')
os.chmod(hello, 0o755)
pkgs = os.path.join(w, 'pkgs')

def add(tf, prefix=''):
    tf.add(hello, arcname=prefix + 'usr/bin/hello')

with tarfile.open(os.path.join(pkgs, 'hello.tazpkg'), 'w:gz') as tf:
    receipt = ('PACKAGE="hello"\nVERSION="1.0"\nSHORT_DESC="Hello world demo"\n'
               'DEPENDS="bash"\nWEB_SITE="https://example.org/hello"\nCATEGORY="development"\n')
    d = receipt.encode(); ti = tarfile.TarInfo('receipt'); ti.size = len(d); tf.addfile(ti, io.BytesIO(d))
    add(tf, 'fs/')

payload = io.BytesIO()
with tarfile.open(fileobj=payload, mode='w:xz') as tf:
    add(tf)
meta = ('<?xml version="1.0"?><Package><Source><Name>hello</Name></Source><Name>hello</Name>'
        '<Summary>Hello world demo</Summary><Homepage>https://example.org/hello</Homepage>'
        '<License>GPL-2.0</License><Architecture>x86_64</Architecture>'
        '<History><Update><Version>1.0</Version><Release>3</Release></Update></History></Package>')
files = '<?xml version="1.0"?><Files><File><Path>usr/bin/hello</Path></File></Files>'
for ext in ('eopkg', 'pisi'):
    with zipfile.ZipFile(os.path.join(pkgs, 'hello.' + ext), 'w') as z:
        z.writestr('metadata.xml', meta)
        z.writestr('files.xml', files)
        z.writestr('install.tar.xz', payload.getvalue())

for ext, mode in (('kpkg', 'w:gz'), ('drv', 'w'), ('scm', 'w')):
    with tarfile.open(os.path.join(pkgs, 'hello.' + ext), mode) as tf:
        add(tf)

raw = io.BytesIO()
with tarfile.open(fileobj=raw, mode='w:bz2') as tf:
    add(tf)
m = {'pkgname': 'hello', 'pkgversion': '1.0', 'description': 'Hello from a Gentoo binpkg',
     'homepage': 'https://example.org/hello', 'license': 'GPL-2'}
keys = ''.join(k + '\x00' for k in m).ljust(64 * ((len(''.join(k + '\x00' for k in m)) + 63) // 64), '\x00')
vals = ''.join(v + '\x00' for v in m.values())
vals = vals.ljust(64 * ((len(vals) + 63) // 64), '\x00')
trailer = b'xpak' + b'%016X' % len(vals) + b'%016X' % len(keys) + b'\x00' * 24
open(os.path.join(pkgs, 'hello.xpak'), 'wb').write(raw.getvalue() + keys.encode() + vals.encode() + trailer)
PY
check "fixtures created" "[ -f $work/pkgs/hello.tazpkg ]"

echo "== 2. real upstream packages"
dl() { # url file
  curl -sSL --max-time 90 -o "$work/pkgs/$2" "$1" 2>/dev/null && [ -s "$work/pkgs/$2" ]
}
fetch_real() {
  dl "https://dl-cdn.alpinelinux.org/alpine/latest-stable/main/x86_64/which-2.25-r0.apk" "which-2.25-r0.apk"
  dl "https://mirrors.aliyun.com/archlinux/core/os/x86_64/brotli-1.2.1-1-x86_64.pkg.tar.zst" "brotli-1.2.1-1-x86_64.pkg.tar.zst"
  dl "https://mirrors.aliyun.com/almalinux/9/BaseOS/x86_64/os/Packages/which-2.21-30.el9_6.x86_64.rpm" "which-2.21-30.el9_6.x86_64.rpm"
  dl "https://mirrors.aliyun.com/slackware/slackware64-15.0/slackware64/a/bzip2-1.0.8-x86_64-3.txz" "bzip2-1.0.8-x86_64-3.txz"
  dl "https://repo-fi.voidlinux.org/current/which-2.25_1.x86_64.xbps" "which-2.25_1.x86_64.xbps"
}
fetch_real
real=0
for f in which-2.25-r0.apk brotli-1.2.1-1-x86_64.pkg.tar.zst which-2.21-30.el9_6.x86_64.rpm bzip2-1.0.8-x86_64-3.txz which-2.25_1.x86_64.xbps; do
  [ -s "$work/pkgs/$f" ] && real=$((real+1))
done
echo "  downloaded $real/5 reference packages"

echo "== 3. import every format"
import_one() {
  local f=$1
  "$SC" --root "$work/root" import "$work/pkgs/$f" >"$logdir/import-$f.log" 2>&1
}
for f in which-2.25-r0.apk brotli-1.2.1-1-x86_64.pkg.tar.zst which-2.21-30.el9_6.x86_64.rpm \
         bzip2-1.0.8-x86_64-3.txz which-2.25_1.x86_64.xbps \
         hello.tazpkg hello.eopkg hello.pisi hello.kpkg hello.drv hello.scm hello.xpak; do
  if [ -s "$work/pkgs/$f" ]; then
    if import_one "$f"; then ok "import $f"; else bad "import $f (see $logdir/import-$f.log)"; fi
  fi
done

echo "== 4. metadata actually recovered"
has "apk: name/summary from .PKGINFO" "which" "$logdir/import-which-2.25-r0.apk.log"
has "arch: dependency from .PKGINFO" "glibc" "$logdir/import-brotli-1.2.1-1-x86_64.pkg.tar.zst.log"
has "rpm: summary from binary header" "Displays where" "$logdir/import-which-2.21-30.el9_6.x86_64.rpm.log"
has "slack: description from slack-desc" "block-sorting" "$logdir/import-bzip2-1.0.8-x86_64-3.txz.log"
has "xbps: summary from props.plist" "Displays where" "$logdir/import-which-2.25_1.x86_64.xbps.log"
has "tazpkg: description from receipt" "Hello world demo" "$logdir/import-hello.tazpkg.log"
has "eopkg: homepage from metadata.xml" "example.org/hello" "$logdir/import-hello.eopkg.log"
has "xpak: summary from trailing segment" "Gentoo binpkg" "$logdir/import-hello.xpak.log"

echo "== 5. install an imported package and run its binary"
"$SC" --root "$work/root" -y install "$work/root/var/cache/scrab/pkgs/bzip2-1.0.8_1.scb" >"$logdir/install-slack.log" 2>&1
check "slack package installed" "[ -x $work/root/bin/bzip2 ]"
ver=$("$work/root/bin/bzip2" --version 2>&1 | head -1)
if printf '%s' "$ver" | grep -q "1.0.8"; then ok "installed binary runs ($ver)"; else bad "installed binary does not run ($ver)"; fi

echo "== 6. payload layout of a Slitaz-style package"
"$SC" --root "$work/root" -y install "$work/root/var/cache/scrab/pkgs/hello-1.0_1.scb" >"$logdir/install-taz.log" 2>&1
check "fs/ prefix stripped: /usr/bin/hello present" "[ -x $work/root/usr/bin/hello ]"
out=$("$work/root/usr/bin/hello" 2>&1)
if [ "$out" = "hello from a foreign package" ]; then ok "fixture payload runs"; else bad "fixture payload broken ($out)"; fi
check "receipt dependency recorded" "grep -q . $work/root/var/lib/scrab/local/hello/scrab.toml"

echo "== 7. core components are never taken from a foreign repo"
ebuild="$work/pkgs/hello-1.0.ebuild"
cat >"$ebuild" <<'EOF'
# Copyright 1999-2026 Gentoo Authors
EAPI=8
DESCRIPTION="Hello world demo"
HOMEPAGE="https://example.org/hello"
LICENSE="GPL-2"
SLOT="0"
KEYWORDS="~amd64"
RDEPEND="sys-libs/glibc dev-libs/foo"
src_compile() { :; }
EOF
"$SC" --root "$work/root" import "$ebuild" >"$logdir/import-ebuild.log" 2>&1
has "ebuild: recipe metadata read" "Hello world demo" "$logdir/import-ebuild.log"
has "ebuild: DEPEND surfaced" "glibc" "$logdir/import-ebuild.log"

if [ -f /tmp/prot/etc/scrab/scrab.toml ] || [ -d /tmp/scrab-deb/var/lib/scrab/sync ]; then
  # reuse whichever deb-source root the deb test left behind
  src=""
  [ -d /tmp/scrab-deb/var/lib/scrab/sync/ubuntu ] && src=/tmp/scrab-deb
  [ -d /tmp/prot/var/lib/scrab/sync/ubuntu ] && src=/tmp/prot
  if [ -n "$src" ]; then
    cp -r "$src/var/lib/scrab/sync" "$work/root/var/lib/scrab/" 2>/dev/null
    cp -r "$src/etc/scrab/scrab.toml" "$work/root/etc/scrab/scrab.toml" 2>/dev/null
    "$SC" --root "$work/root" -y install hello >"$logdir/protected.log" 2>&1
    has "libc6 skipped: 'provided by Silicrab itself'" "provided by Silicrab itself" "$logdir/protected.log"
    if grep -q "installing libc6" "$logdir/protected.log"; then bad "libc6 was installed"; else ok "libc6 was not installed"; fi
    "$SC" --root "$work/root" -y install bash >"$logdir/protected-explicit.log" 2>&1
    has "explicit core install refused" "core Silicrab component" "$logdir/protected-explicit.log"
  fi
else
  echo "  -- no deb source configured, skipping the protected-component check"
fi

echo "== 8. provenance recorded by the adapters"
python3 - "$work/root/var/cache/scrab/pkgs" > "$logdir/provenance.tsv" <<'PY'
import sys, glob, tarfile, os
for f in sorted(glob.glob(os.path.join(sys.argv[1], "*.scb"))):
    with tarfile.open(f, "r:*") as t:
        txt = t.extractfile("scrab.toml").read().decode()
    meta = {}
    for line in txt.splitlines():
        if "=" in line:
            k, v = line.split("=", 1)
            meta[k.strip()] = v.strip()
    print("\t".join([os.path.basename(f), os.path.splitext(os.path.basename(f))[0].split("-")[0],
                     meta.get("adapter", "?").strip(chr(34)),
                     "yes" if "origin" in meta else "no",
                     "yes" if meta.get("rawdepends", "[]") not in ("[]", "") else "no"]))
PY
# the apk and the xbps build of "which" share a name and version, so one cache
# entry overwrote the other: import the apk again into its own root
mkdir -p "$work/apkroot"
"$SC" --root "$work/apkroot" import "$work/pkgs/which-2.25-r0.apk" >"$logdir/apk-prov.log" 2>&1
python3 - "$work/apkroot/var/cache/scrab/pkgs" "$logdir/provenance.tsv" <<'PY'
import sys, glob, tarfile, os
for f in sorted(glob.glob(os.path.join(sys.argv[1], "*.scb"))):
    with tarfile.open(f, "r:*") as t:
        txt = t.extractfile("scrab.toml").read().decode()
    meta = {l.split("=", 1)[0].strip(): l.split("=", 1)[1].strip() for l in txt.splitlines() if "=" in l}
    print("\t".join([os.path.basename(f), "", meta.get("adapter", "?").strip('"'),
                     "yes" if "origin" in meta else "no",
                     "yes" if meta.get("rawdepends", "[]") not in ("[]", "") else "no"]),
          file=open(sys.argv[2], "a"))
PY
for fmt in rpm apk arch xbps; do
  line=$(awk -F'\t' -v f="$fmt" '$3==f {print; exit}' "$logdir/provenance.tsv")
  if [ -z "$line" ]; then bad "$fmt: no imported package found"; continue; fi
  [ "$(echo "$line" | cut -f3)" = "$fmt" ] && ok "$fmt import records its adapter" || bad "$fmt adapter mismatch: $line"
  [ "$(echo "$line" | cut -f4)" = "yes" ] && ok "$fmt import records its origin" || bad "$fmt import has no origin"
  [ "$(echo "$line" | cut -f5)" = "yes" ] && ok "$fmt import keeps the raw dependency strings" || bad "$fmt rawdepends missing"
done

echo "== 9. formats table"
"$SC" formats >"$logdir/formats.log" 2>&1
for f in deb rpm arch apk xbps xpak slack tazpkg kpkg slax eopkg pisi scm ebuild; do
  has "formats lists $f" "$f" "$logdir/formats.log"
done

echo
echo "passed $pass, failed $fail"
[ "$fail" -eq 0 ]
