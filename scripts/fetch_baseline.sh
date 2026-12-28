#!/bin/sh
# Fetch the immutable Python-to-Go upgrade fixture without rebuilding 1.x.
set -eu
mkdir -p "$1"
cd "$1"
base=https://github.com/KJaebye/domino/releases/download/v1.3.5
for name in SHA256SUMS release.json domino-runtime-1.3.5.tar.gz domino.rb.in domino_proxy-1.3.5-py3-none-any.whl; do
    test ! -e "$name"
    curl --proto '=https' --retry 3 -fsSL "$base/$name" -o "$name"
done
echo '601bb2f23e34d827cfec9a32dec8a55b74b36796bccce2144e0b10f22740dc53  SHA256SUMS' | shasum -a 256 -c -
shasum -a 256 -c SHA256SUMS
