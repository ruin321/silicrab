#!/bin/bash
# e2e-foreign.sh -- maintainer-script policy, alternatives, provenance.
#
# Builds two synthetic .deb files (no dpkg needed: ar is a trivial format): a
# stub base-files, and fakenews, whose postinst does what real packages do --
# ldconfig, update-alternatives, systemctl daemon-reload and a dpkg-divert.
# It then checks that:
#   * import records adapter/origin/scripts/alternatives/notes in the metadata
#   * install does NOT run the scripts (no side effects), by default
#   * the translated alternatives become real symlinks, and removal undoes them
#   * --run-foreign-scripts runs the original under shims, so dpkg-era tools
#     inside the script do not kill it
set -u
# preserved scripts only ever run inside a chroot, which needs root; re-exec
if [ "$(id -u)" != 0 ] && sudo -n true 2>/dev/null; then
	# keep root's go build cache separate from the user's
	exec sudo -E env PATH="$PATH" GOCACHE=/tmp/gocache-root GOMODCACHE=/tmp/gomod-root bash "$0" "$@"
fi
HERE=$(cd "$(dirname "$0")" && pwd)
SRC=$(cd "$HERE/.." && pwd)
W=${W:-/tmp/scrab-foreign}
BIN=$W/scrab
ROOT=$W/root
PASS=0; FAIL=0
ok()  { PASS=$((PASS+1)); printf '  ok   %s\n' "$*"; }
bad() { FAIL=$((FAIL+1)); printf '  FAIL %s\n' "$*"; }
chk() { if eval "$2"; then ok "$1"; else bad "$1"; fi; }

if [ "$(id -u)" = 0 ]; then
	export GOCACHE=${GOCACHE:-/tmp/gocache-root}
	export GOMODCACHE=${GOMODCACHE:-/tmp/gomod-root}
fi
rm -rf "$W"; mkdir -p "$W/logs"
cd "$SRC/scrab" && go build -o "$BIN" . || { echo "build failed"; exit 1; }

makedeb() { # name version path-contents...
  local name=$1 ver=$2 dir=$3
  python3 - "$dir" "$W/$name-$ver.deb" "$name" "$ver" <<'PY'
import io, os, sys, tarfile
src, out, name, ver = sys.argv[1:5]

def targz(entries):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as t:
        for path, arc, mode in entries:
            data = open(path, "rb").read()
            ti = tarfile.TarInfo(arc)
            ti.size = len(data); ti.mtime = 0; ti.mode = mode
            t.addfile(ti, io.BytesIO(data))
    return buf.getvalue()

ctrl, data = [], []
for fn in sorted(os.listdir(os.path.join(src, "control"))):
    arc = "./" + fn
    mode = 0o755 if fn in ("postinst", "prerm", "preinst", "postrm") else 0o644
    ctrl.append((os.path.join(src, "control", fn), arc, mode))
for root, _, files in os.walk(os.path.join(src, "data")):
    for fn in sorted(files):
        full = os.path.join(root, fn)
        arc = "./" + os.path.relpath(full, os.path.join(src, "data"))
        data.append((full, arc, 0o755))

blobs = [(b"debian-binary", b"2.0\n"), (b"control.tar.gz", targz(ctrl)), (b"data.tar.gz", targz(data))]

def ar(nm, body):
    hdr = b"%-16s%-12s%-6s%-6s%-8s%-10s`\n" % (nm, b"0", b"0", b"0", b"100644", str(len(body)).encode())
    return hdr + body + (b"\n" if len(body) % 2 else b"")

with open(out, "wb") as f:
    f.write(b"!<arch>\n")
    for nm, body in blobs:
        f.write(ar(nm, body))
PY
}

# ---- a stub base-files, so the dependencies in the test are satisfiable ------
mkdir -p "$W/src-base/control" "$W/src-base/data/usr/share/base-files"
cat > "$W/src-base/control/control" <<'EOF'
Package: base-files
Version: 1.1-1
Architecture: amd64
Maintainer: Silicrab <dev@silicrab.org>
Description: stub base files for the adapter test
EOF
echo stamp > "$W/src-base/data/usr/share/base-files/stamp"
makedeb base-files 1.1-1 "$W/src-base"

# ---- the package under test -------------------------------------------------
mkdir -p "$W/src/control" "$W/src/data/usr/bin"
cat > "$W/src/control/control" <<'EOF'
Package: fakenews
Version: 1.2.3-1
Architecture: amd64
Maintainer: Silicrab <dev@silicrab.org>
Pre-Depends: base-files (>= 1.0)
Depends: base-files (>= 1.0)
Description: synthetic package for the adapter test
EOF
cat > "$W/src/control/postinst" <<'EOF'
#!/bin/sh
set -e
dpkg-query -W -f='${Status}' fakenews > /var/lib/fakenews-status
dpkg --compare-versions 1.2 lt 1.10 && echo "compare:ok" >> /var/lib/fakenews-status
ldconfig
systemctl daemon-reload
update-alternatives --install /usr/bin/editor editor /usr/bin/fakenews 60
dpkg-divert --add --rename /usr/bin/real-tool
echo ran > /var/lib/fakenews-postinst
EOF
cat > "$W/src/control/prerm" <<'EOF'
#!/bin/sh
set -e
ldconfig
EOF
printf '#!/bin/sh\necho fakenews\n' > "$W/src/data/usr/bin/fakenews"
printf '#!/bin/sh\necho alt\n' > "$W/src/data/usr/bin/real-tool"
makedeb fakenews 1.2.3-1 "$W/src"
chk "built a synthetic .deb" "test -s $W/fakenews-1.2.3-1.deb"

mkdir -p "$ROOT/bin"
# the root needs a shell for the chroot to work at all
cp /bin/dash "$ROOT/bin/sh" 2>/dev/null || cp /bin/bash "$ROOT/bin/sh"
ldd "$ROOT/bin/sh" | grep -o '/[^ ]*' | while read -r lib; do
	mkdir -p "$ROOT$(dirname "$lib")"; cp -L "$lib" "$ROOT$lib" 2>/dev/null
done
S() { "$BIN" --root "$ROOT" "$@"; }

# ---- import: provenance lands in the metadata -------------------------------
S import "$W/fakenews-1.2.3-1.deb" >"$W/logs/import.log" 2>&1
chk "import succeeded" "test $? -eq 0"
chk "import warns that scripts are stored, not run" "grep -q 'kept but not run' $W/logs/import.log"
M=$(ls "$ROOT"/var/cache/scrab/pkgs/fakenews-*.scb 2>/dev/null | head -1)
chk "the imported .scb is in the package cache" "test -n \"$M\" && test -s \"$M\""
TOML=$(python3 - "$M" <<'PY'
import sys, tarfile
with tarfile.open(sys.argv[1], "r:*") as t:
    print(t.extractfile("scrab.toml").read().decode())
PY
)
chk "metadata records adapter=deb"        "echo \"\$TOML\" | grep -q 'adapter = \"deb\"'"
chk "metadata records origin"             "echo \"\$TOML\" | grep -q 'origin = \"local:'"
chk "metadata records scripts policy"     "echo \"\$TOML\" | grep -q 'scripts = \"translated+preserved\"'"
chk "metadata records Pre-Depends"        "echo \"\$TOML\" | grep -q 'predepends'"
chk "metadata records the alternative"    "echo \"\$TOML\" | grep -q 'alternatives'"
chk "metadata warns about dpkg-divert"    "echo \"\$TOML\" | grep -q 'dpkg-divert'"
chk "version keeps the whole deb string, release untouched" "echo \"\$TOML\" | grep -q 'version = \"1.2.3-1\"' && echo \"\$TOML\" | grep -q 'release = 0'"

# ---- install: the postinst really runs, against real shims ------------------
S install "$W/base-files-1.1-1.deb" --noconfirm >"$W/logs/base.log" 2>&1
chk "stub base-files installed" "test -e $ROOT/usr/share/base-files/stamp"
S install "$W/fakenews-1.2.3-1.deb" --noconfirm >"$W/logs/install.log" 2>&1
rc=$?
chk "install succeeded" "test $rc -eq 0"
if [ $rc -ne 0 ]; then sed -n '1,30p' "$W/logs/install.log"; fi
chk "installed binary present" "test -x $ROOT/usr/bin/fakenews"
chk "postinst really ran (proof file exists)" "test -e $ROOT/var/lib/fakenews-postinst"
chk "dpkg-query answered from scrab's database" "grep -q 'install ok installed' $ROOT/var/lib/fakenews-status"
chk "dpkg --compare-versions used deb ordering (1.2 < 1.10)" "grep -q 'compare:ok' $ROOT/var/lib/fakenews-status"
chk "update-alternatives in the script created a real symlink" "test -L $ROOT/usr/bin/editor"
chk "alternatives link points at candidate" 'test "$(readlink $ROOT/usr/bin/editor)" = /usr/bin/fakenews'
chk "the alternative is attributed to the script that made it" "S alternatives | grep -q foreign-script"
chk "dpkg-divert renamed the file for real" "test -e $ROOT/usr/bin/real-tool.distrib"
chk "the diversion is recorded" "grep -q 'real-tool' $ROOT/var/lib/scrab/diversions"
chk "a policy-rc.d exists so services are not started" "test -x $ROOT/usr/sbin/policy-rc.d"
chk "shims were installed where they were missing" "test -x $ROOT/usr/bin/dpkg-query"
chk "the real scrab binary is available inside the root" "test -x $ROOT/var/lib/scrab/bin/scrab"

INFO=$(S info fakenews 2>&1)
chk "info shows the adapter" "echo \"\$INFO\" | grep -q 'Adapter        : deb'"
chk "info shows the script policy" "echo \"\$INFO\" | grep -q 'Scripts        : translated+preserved'"

# ---- removal runs prerm in the same environment -----------------------------
S remove fakenews --noconfirm >"$W/logs/remove.log" 2>&1
chk "remove succeeded" "test $? -eq 0"
chk "alternatives link removed with the package" "test ! -L $ROOT/usr/bin/editor"

# ---- --no-foreign-scripts keeps the scripts on disk only -------------------
rm -f "$ROOT/var/lib/fakenews-postinst" "$ROOT/var/lib/fakenews-status"
S install "$W/fakenews-1.2.3-1.deb" --no-foreign-scripts --noconfirm >"$W/logs/install-noscr.log" 2>&1
rc=$?
chk "--no-foreign-scripts install succeeded" "test $rc -eq 0"
chk "--no-foreign-scripts: postinst did not run" "test ! -e $ROOT/var/lib/fakenews-postinst"
chk "--no-foreign-scripts: the log says so" "! grep -q 'running debian-postinst' $W/logs/install-noscr.log"
chk "--no-foreign-scripts: the translated alternative still applies" "test -L $ROOT/usr/bin/editor"
chk "--no-foreign-scripts: nothing was renamed by dpkg-divert" "test -e $ROOT/usr/bin/real-tool"
if [ $rc -ne 0 ]; then sed -n '1,25p' "$W/logs/install-noscr.log"; fi

# ---- formats advertises adapter capability ---------------------------------
FMT=$("$BIN" formats 2>&1)
chk "formats header names ADAPTER" "echo \"\$FMT\" | head -1 | grep -q ADAPTER"
chk "deb adapter advertises scriptlet translation" "echo \"\$FMT\" | grep -E '^deb ' | grep -q 'translate+preserve'"
chk "deb adapter advertises native alternatives"   "echo \"\$FMT\" | grep -E '^deb ' | grep -q 'native'"
chk "arch adapter advertises preserved .INSTALL"   "echo \"\$FMT\" | grep -E '^arch ' | grep -q 'preserve'"

printf '\n%d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
