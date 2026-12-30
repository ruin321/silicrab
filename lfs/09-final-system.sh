#!/bin/bash
# lfs/09-final-system.sh -- run INSIDE the chroot (/ is the new system).
#
# This stage does three things:
#   1. retires the temporary toolchain
#   2. installs scrab, the package manager, so everything after this point is a
#      package instead of a hand-rolled "configure && make install"
#   3. builds and installs a package through scrab to prove the loop closes
#
# The full chapter-8 package list is still to be turned into recipes; see the
# table printed at the end and lfs/README.md.
set -euo pipefail
if [ ! -f /etc/silicrab-release ]; then :; fi

echo
echo "============================================================"
echo "  Silicrab Linux -- 09 final system (inside chroot)"
echo "============================================================"

echo ":: retiring the temporary toolchain"
rm -rf /tools
mkdir -pv /usr/lib/gcc

echo ":: installing scrab"
# the static binary was copied to /sources by the driver before entering
if [ -x /sources/scrab ]; then
	install -Dm755 /sources/scrab /usr/bin/scrab
else
	echo "warning: /sources/scrab not found, scrab will not be available inside the image"
fi

mkdir -p /etc/scrab
cat > /etc/scrab/scrab.toml <<'EOF'
[options]
arch = "x86_64"
require_signature = true
jobs = 2

[[repo]]
name = "official"
url = "https://repo.silicrab.org/official"
EOF

cat > /etc/silicrab-release <<'EOF'
NAME="Silicrab Linux"
ID=silicrab
VERSION="0.1"
PRETTY_NAME="Silicrab Linux 0.1 (Scrab)"
EOF

if [ ! -x /usr/bin/scrab ]; then
	echo "cannot continue without scrab"
	exit 1
fi

echo ":: building a package with scrab (self-test)"
if [ -d /sources/recipes/hello ]; then
	scrab build /sources/recipes/hello --outdir /sources/pkgs
	scrab install /sources/pkgs/hello-2.12.2-1.scb --noconfirm
	/usr/bin/hello
	scrab list --installed
else
	echo "  (recipe bundle not copied into /sources, skipping)"
fi

echo
echo ":: packages still to be turned into recipes:"
cat <<'EOF'
   bash coreutils diffutils file findutils gawk grep gzip make patch sed tar xz
   e2fsprogs util-linux kmod procps iana-etc tzdata shadow pkgconf ncurses
   readline openssl curl git python3 vim
   Each one is a directory with scrab.toml + Scrabuild; the hello recipe is the
   template. Until they exist, install them with configure && make inside the
   chroot and record the result with "scrab build" against a repack recipe.
EOF
