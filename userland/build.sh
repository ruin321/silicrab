#!/bin/bash
# Build the Silicrab userland (sx) as one static binary per architecture.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$here/../bin}
mkdir -p "$out"
if [ -z "${GO:-}" ]; then
    if command -v go >/dev/null 2>&1; then GO=go; else GO=/opt/go/bin/go; fi
fi
cd "$here"
# font.bin is baked from the host's DejaVu/Noto (mkfont.py) and embedded into the
# binary, so it is a build product: regenerate it instead of committing 3.7 MiB
# of compressed glyphs.
if [ ! -s font.bin ] || [ mkfont.py -nt font.bin ]; then
    python3 mkfont.py font.bin
fi
for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=linux GOARCH=$arch "$GO" build -trimpath -ldflags '-s -w' \
        -o "$out/sx-linux-$arch" .
    echo "built $out/sx-linux-$arch"
done
