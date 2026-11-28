#!/bin/sh
# Prints the private companion directory: $HACHI_PRIVATE, or hachi-private
# next to the main checkout, so every worktree of this repo shares one.
# Exits 1 (and prints nothing) when it does not exist.
set -eu
if [ -n "${HACHI_PRIVATE:-}" ]; then
  d=$HACHI_PRIVATE
else
  common=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || exit 1
  d=$(dirname "$(dirname "$common")")/hachi-private
fi
[ -d "$d" ] || exit 1
cd "$d" && pwd
