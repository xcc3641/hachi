#!/usr/bin/env bash
# Links the files of the private companion directory (scripts/private-dir.sh)
# into this checkout: every file under <private>/overlay/<path> appears at
# <path> as a symlink, and <path> goes into .git/info/exclude so git never
# tracks it. Links whose target is gone are removed. Also points this repo's
# hooks at <private>/hooks when that exists. Safe to run again.
set -euo pipefail
P=$(scripts/private-dir.sh) || { echo "private-link: no hachi-private next to the main checkout (or \$HACHI_PRIVATE)" >&2; exit 1; }
root=$(git rev-parse --show-toplevel)
excl=$(git rev-parse --path-format=absolute --git-common-dir)/info/exclude
mkdir -p "$(dirname "$excl")"
touch "$excl"

# Stale links into the overlay.
find "$root" -path "$root/.git" -prune -o -type l -print0 | while IFS= read -r -d '' l; do
  t=$(readlink "$l")
  case $t in "$P/overlay/"*) [ -e "$t" ] || rm "$l" ;; esac
done

n=0
while IFS= read -r -d '' f; do
  rel=${f#"$P/overlay/"}
  # git does not follow a symlinked .gitignore; the excludes below cover it
  case $rel in .gitignore | */.gitignore) continue ;; esac
  dst=$root/$rel
  if [ -L "$dst" ]; then
    [ "$(readlink "$dst")" = "$f" ] || ln -sfn "$f" "$dst"
  elif [ -e "$dst" ]; then
    echo "private-link: $rel exists in the checkout and is not a link; refusing" >&2
    exit 1
  else
    mkdir -p "$(dirname "$dst")"
    ln -s "$f" "$dst"
  fi
  grep -qxF "/$rel" "$excl" || echo "/$rel" >> "$excl"
  n=$((n + 1))
done < <(find "$P/overlay" -type f -print0)

if [ -d "$P/hooks" ]; then
  git config core.hooksPath "$P/hooks"
fi
echo "private-link: $n files from $P"
