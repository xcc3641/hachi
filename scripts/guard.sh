#!/usr/bin/env bash
# Leak guard for this (public) repo.
#
#   scripts/guard.sh structure        layout rules only; needs nothing private
#   scripts/guard.sh tracked          + content of every tracked file   (make ci)
#   scripts/guard.sh staged           + content of the index            (pre-commit)
#   scripts/guard.sh push OLD NEW     + every blob in OLD..NEW and the
#                                       author / committer / message of every
#                                       commit, the message of a pushed tag
#                                       (pre-push; OLD all zeros = new ref)
#
# Layout rules: real-data tests (*_realdata_test.go), fixtures (*/realdata/)
# and docs/notes/ are never tracked (the first two are links from the private
# directory, see scripts/private-link.sh); .gz, .json and binary files only
# under the prefixes in scripts/guard/fixture-dirs.txt.
#
# Commit e-mails: GitHub noreply or <private>/allowed-emails.txt; anything
# else fails the push.
#
# Content rules need the private directory (scripts/private-dir.sh) and fail
# without it:
#   - <private>/wordlist.txt: one PCRE per line, case-insensitive
#   - every UUID, long hex string, IPv4 address, e-mail and domain that the
#     private files contain, minus scripts/guard/common.txt
#   - gitleaks with scripts/guard/gitleaks.toml
# .gz files are checked decompressed. Any hit fails with file and line.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
cd "$root"
G=$root/scripts/guard
mode=${1:-tracked}
fail=0
say() { printf '%s\n' "$*" >&2; }

work=$(mktemp -d "${TMPDIR:-/tmp}/hachi-guard.XXXXXX")
trap 'rm -rf "$work"' EXIT

# --- layout -----------------------------------------------------------------
structure() {
  local list=$1 bad
  bad=$(grep -E '(_realdata_test\.go$|(^|/)realdata/|^docs/notes/)' "$list" || true)
  if [ -n "$bad" ]; then
    say "guard: real-data files and docs/notes/ stay in the private directory, not in git:"
    say "$bad"
    fail=1
  fi
  bad=""
  while IFS= read -r f; do
    case $f in
      *.gz | *.json | *.ndjson) ;;
      *) [ -s "$f" ] && ! grep -Iq . "$f" 2>/dev/null || continue ;;
    esac
    ok=0
    while IFS= read -r p; do
      case $p in '' | '#'*) continue ;; esac
      case $f in "$p"*) ok=1 && break ;; esac
    done < "$G/fixture-dirs.txt"
    [ "$ok" = 1 ] || bad="$bad$f"$'\n'
  done < "$list"
  if [ -n "$bad" ]; then
    say "guard: .gz / .json / binary file outside scripts/guard/fixture-dirs.txt:"
    say "${bad%$'\n'}"
    fail=1
  fi
}

# --- content ----------------------------------------------------------------
content() {
  local dir=$1 P
  P=$(scripts/private-dir.sh) || {
    say "guard: no private directory (hachi-private next to the main checkout, or \$HACHI_PRIVATE): cannot check content"
    exit 1
  }
  [ -s "$P/wordlist.txt" ] || { say "guard: $P/wordlist.txt is missing or empty"; exit 1; }
  grep -v '^#' "$P/wordlist.txt" | sed '/^[[:space:]]*$/d' > "$work/words"
  # Tokens of the private files (the overlay and any extra list).
  {
    find "$P/overlay" "$P/docs" -type f -print0 2>/dev/null | xargs -0 rg -o -I -N --no-filename -P \
      '\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b|\b[0-9a-fA-F]{24,}\b|\b(?:\d{1,3}\.){3}\d{1,3}\b|[\w.+-]+@[\w-]+\.[\w.]+|\b(?:[a-z0-9-]+\.)+(?:com|net|org|io|dev|app|jp|cn|cloud|me|co|xyz|ai)\b' 2>/dev/null || true
    [ -f "$P/tokens.txt" ] && grep -v '^#' "$P/tokens.txt" || true
    # this machine's git e-mails, unless allowed
    { git config --global user.email; git config user.email; } 2>/dev/null | sort -u | grep -vxE "$(allowed_re)" || true
  } | grep -v ' ' | sed '/^$/d' | sort -u |
    # obviously fake values (aaaa…, 0123456789abcdef…, example domains, the
    # com.acme / com.example demo packages, Sentry's Contexts.app) are not private
    perl -ne 'my %c; $c{lc $_}++ for grep /[0-9a-z]/i, split //; print if keys(%c) >= 6 && !/0123456789abcdef|fedcba9876543210|\bexample\.(?:com|org|net)\b|\.example\b|^com\.(?:acme|example|abc)\.|^(?:\w+@)?com\.(?:acme|example)\b|^contexts\.app$/i' |
    grep -vxiF -f <(grep -v '^#' "$G/common.txt" | sed '/^$/d') > "$work/tokens" || true

  local hits=$work/hits
  : > "$hits"
  (cd "$dir" && rg -n -i -a -P --hidden -g '!*.gz' -f "$work/words" . || true) >> "$hits"
  [ -s "$work/tokens" ] && (cd "$dir" && rg -n -i -a -F --hidden -g '!*.gz' -f "$work/tokens" . || true) >> "$hits"
  while IFS= read -r -d '' g; do
    gzip -dc "$g" > "$work/gz" 2>/dev/null || continue
    rel=${g#"$dir"/}
    rg -n -i -a -P -o -f "$work/words" "$work/gz" | head -5 | sed "s|^|$rel (gunzipped):|" >> "$hits" || true
    [ -s "$work/tokens" ] && { rg -n -i -a -F -o -f "$work/tokens" "$work/gz" | head -5 | sed "s|^|$rel (gunzipped):|" >> "$hits" || true; }
  done < <(find "$dir" -name '*.gz' -print0)
  if [ -s "$hits" ]; then
    say "guard: private identifiers found:"
    cut -c1-240 "$hits" | sed 's|^\./||' >&2
    fail=1
  fi

  if command -v gitleaks >/dev/null; then
    if ! gitleaks dir "$dir" --no-banner --redact --config "$G/gitleaks.toml" > "$work/gitleaks" 2>&1; then
      say "guard: gitleaks:"
      cat "$work/gitleaks" >&2
      fail=1
    fi
  else
    say "guard: gitleaks is not installed (brew install gitleaks)"
    fail=1
  fi
}

# --- commit metadata --------------------------------------------------------
# Author / committer e-mails allowed in pushed commits: GitHub noreply, plus
# <private>/allowed-emails.txt (one per line). Every other address fails.
allowed_re() {
  local P extra=""
  P=$(scripts/private-dir.sh 2>/dev/null) || true
  if [ -n "$P" ] && [ -f "$P/allowed-emails.txt" ]; then
    extra=$(grep -v '^#' "$P/allowed-emails.txt" | sed '/^$/d' | sed 's/[.+]/\\&/g' | paste -sd'|' -)
  fi
  printf '[A-Za-z0-9._+-]+@users\\.noreply\\.github\\.com%s' "${extra:+|$extra}"
}
meta_emails() {
  local bad
  bad=$(grep -oE '<[^<> ]+@[^<> ]+>' "$1" | tr -d '<>' | sort -u | grep -vxE "$(allowed_re)" || true)
  if [ -n "$bad" ]; then
    say "guard: commit author / committer e-mail not allowed (GitHub noreply or <private>/allowed-emails.txt):"
    say "$bad"
    fail=1
  fi
}
# The metadata with the allowed addresses masked, for the content scan.
allowed_only() {
  sed -E "s/$(allowed_re)/<allowed-email>/g" "$1"
}

case $mode in
  structure | tracked)
    git ls-files > "$work/list"
    structure "$work/list"
    if [ "$mode" = tracked ]; then
      mkdir -p "$work/tree"
      # the content of git's index, not the working tree (links into the
      # private directory are not tracked, so they are not scanned)
      git checkout-index -a --prefix="$work/tree/"
      content "$work/tree"
    fi
    ;;
  staged)
    git diff --cached --name-only --diff-filter=ACMR > "$work/list"
    structure "$work/list"
    mkdir -p "$work/tree"
    git checkout-index -a --prefix="$work/tree/"
    content "$work/tree"
    ;;
  push)
    old=${2:?push needs OLD NEW} new=${3:?push needs OLD NEW}
    mkdir -p "$work/tree"
    : > "$work/meta"
    # An annotated tag: its message is checked too, then the commit it names.
    if [ "$(git cat-file -t "$new")" = tag ]; then
      git cat-file tag "$new" >> "$work/meta"
      new=$(git rev-parse "$new^{commit}")
    fi
    if [ "$old" = 0000000000000000000000000000000000000000 ]; then
      range=("$new" --not --remotes)
    else
      range=("$old..$new")
    fi
    git ls-tree -r --name-only "$new" > "$work/list"
    structure "$work/list"
    git rev-list --objects "${range[@]}" | while read -r sha path; do
      [ -n "${path:-}" ] || continue
      [ "$(git cat-file -t "$sha")" = blob ] || continue
      mkdir -p "$work/tree/$(dirname "$path")"
      git cat-file -p "$sha" > "$work/tree/$path.$sha"
      case $path in *.gz) mv "$work/tree/$path.$sha" "$work/tree/$path.$sha.gz" ;; esac
    done
    # Commit metadata: author / committer and message of every pushed commit.
    git log --format='commit %H%n%an <%ae>%n%cn <%ce>%n%B' "${range[@]}" >> "$work/meta"
    meta_emails "$work/meta"
    allowed_only "$work/meta" > "$work/tree/.push-metadata.txt"
    content "$work/tree"
    ;;
  *) say "usage: scripts/guard.sh structure|tracked|staged|push OLD NEW"; exit 2 ;;
esac

if [ "$fail" != 0 ]; then
  say "guard: FAILED ($mode)"
  exit 1
fi
echo "guard: ok ($mode)"
