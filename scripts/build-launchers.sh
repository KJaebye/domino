#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
# Exclude workspace revision metadata so CLI-only edits cannot change the app.
set -eu
out=cmd/domino/launcherdata
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -f "$work/Domino" "$work/Domino.gz"; rmdir "$work"' EXIT
for arch in arm64 amd64; do
    CGO_ENABLED=0 GOOS=darwin GOARCH=$arch go build -buildvcs=false -trimpath \
        -ldflags='-s -w -buildid=' -o "$work/Domino" ./cmd/domino-launcher
    gzip -n -c "$work/Domino" > "$work/Domino.gz"
    if ! cmp -s "$work/Domino.gz" "$out/$arch.gz"; then
        mv "$work/Domino.gz" "$out/$arch.gz"
    fi
done
