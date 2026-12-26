#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
set -eu
project=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
if [ -x "$project/cli/domino" ]; then
    exec "$project/cli/domino" init "$@"
fi
exec "$project/domino" init "$@"
