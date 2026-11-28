#!/usr/bin/env bash
# Ported from crashlite scripts/test-sentrycli-upload.sh @7ce0ebf (author: Hugo).
#
# Replays, with a real sentry-cli binary against a running hachi, the exact
# command lines sentry_dart_plugin 3.4.0 runs for ClipApp's pubspec config
# (upload_debug_symbols, dart_symbol_map_path, commits: false,
# upload_sources: false, no --wait), then the Sentry Gradle plugin's
# upload-proguard. Every command must exit 0 and print no error / warning.
#
#   SENTRY_CLI=/path/to/sentry-cli HACHI_URL=http://127.0.0.1:18125 \
#   HACHI_TOKEN=hk_up_… [HACHI_ORG=crashlite] [HACHI_PROJECT=clipapp] \
#   [RELEASE=com.acme.tide@3.1.1+149] bash scripts/test-sentrycli-upload.sh
#
# ALLOW_TOKEN_FORMAT_WARNING=1 (default) tolerates sentry-cli's client-side
# "Unrecognized auth token format" line, which every hk_up_ / tindra_ token
# triggers. The script never talks to anything
# but HACHI_URL: it runs sentry-cli with an empty HOME and no SENTRY_* env.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
: "${SENTRY_CLI:?set SENTRY_CLI to the sentry-cli binary}"
: "${HACHI_URL:?set HACHI_URL, e.g. http://127.0.0.1:18125}"
: "${HACHI_TOKEN:?set HACHI_TOKEN to an upload token}"
ORG="${HACHI_ORG:-crashlite}"
PROJECT="${HACHI_PROJECT:-clipapp}"
RELEASE="${RELEASE:-com.acme.tide@3.1.1+149}"
ALLOW_TOKEN_FORMAT_WARNING="${ALLOW_TOKEN_FORMAT_WARNING:-1}"

# Only a local server: the script creates releases and uploads files.
case "$HACHI_URL" in
  http://127.0.0.1:*|http://localhost:*|http://\[::1\]:*) ;;
  *) [ "${HACHI_ALLOW_REMOTE:-}" = 1 ] || { echo "refusing to run against $HACHI_URL (not loopback; HACHI_ALLOW_REMOTE=1 to force)" >&2; exit 2; } ;;
esac

WORK="$(mktemp -d "${TMPDIR:-/tmp}/hachi-sentrycli.XXXXXX.noindex")"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/home" "$WORK/build/debug-info" "$WORK/build/app/outputs/mapping/release"

# Fixtures: the e2e Android build (debug_id bd2d69fa-…) and its obfuscation
# map, the dartsym iOS Mach-O, and the ProGuard mapping.
gunzip -c "$ROOT/internal/symbolicate/testdata/e2e/app.android-arm64.symbols.gz" > "$WORK/build/debug-info/app.android-arm64.symbols"
gunzip -c "$ROOT/third_party/dartsym/testdata/app.ios-arm64.symbols.gz" > "$WORK/build/debug-info/app.ios-arm64.symbols"
gunzip -c "$ROOT/internal/symbolicate/testdata/e2e/obfuscation.map.json.gz" > "$WORK/build/debug-info/obfuscation.map.json"
gunzip -c "$ROOT/internal/symbolicate/testdata/proguard/mapping.txt.gz" > "$WORK/build/app/outputs/mapping/release/mapping.txt"
cd "$WORK"

fail=0
# cli [ENV=VAL…] -- args… : run sentry-cli in a clean env, print, judge.
cli() {
  local envs=()
  while [[ "$1" != "--" ]]; do envs+=("$1"); shift; done
  shift
  echo "\$ sentry-cli $*" | sed "s/$HACHI_TOKEN/<token>/g"
  local out rc=0
  out="$(env -i HOME="$WORK/home" PATH=/usr/bin:/bin ${envs[@]+"${envs[@]}"} "$SENTRY_CLI" "$@" 2>&1)" || rc=$?
  printf '%s\n' "$out" | sed 's/^/    /'
  local judged="$out"
  if [[ "$ALLOW_TOKEN_FORMAT_WARNING" == "1" ]]; then
    judged="$(printf '%s\n' "$out" | grep -v 'Unrecognized auth token format' || true)"
  fi
  if [[ $rc -ne 0 ]] || printf '%s\n' "$judged" | grep -qiE 'error|warn'; then
    echo "    ^^^ FAIL (exit $rc)"
    fail=1
  fi
}
cli_out() { env -i HOME="$WORK/home" PATH=/usr/bin:/bin "$SENTRY_CLI" "$@" 2>/dev/null; }

U=(--url "$HACHI_URL" --auth-token "$HACHI_TOKEN")
OP=(--org "$ORG" --project "$PROJECT")

echo "==> sentry-cli $("$SENTRY_CLI" --version) → $HACHI_URL ($ORG/$PROJECT)"
cli -- "${U[@]}" info

# 1. debug-files upload, once per existing search root, then per symbol file
#    (sentry_dart_plugin _executeCliForDebugSymbols).
for p in build/app/outputs build/debug-info build/debug-info/app.android-arm64.symbols build/debug-info/app.ios-arm64.symbols; do
  cli -- "${U[@]}" debug-files upload "${OP[@]}" "$p"
done

# 2. Dart symbol map per Android/iOS debug file: debug-files check --json for
#    the debug id, prepend ["SENTRY_DEBUG_ID_MARKER", id], upload with
#    SENTRY_URL (no --url), then restore the map.
MAP=build/debug-info/obfuscation.map.json
cp "$MAP" "$WORK/map.orig"
for dbg in build/debug-info/app.android-arm64.symbols build/debug-info/app.ios-arm64.symbols; do
  id="$(cli_out debug-files check --json "$dbg" | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["variants"][0]["debug_id"])')"
  python3 -I - "$WORK/map.orig" "$MAP" "$id" <<'PY'
import json, sys
src, dst, debug_id = sys.argv[1:]
data = json.load(open(src))
json.dump(["SENTRY_DEBUG_ID_MARKER", debug_id] + data, open(dst, "w"))
PY
  echo "    (debug id of $dbg: $id)"
  cli "SENTRY_URL=$HACHI_URL" -- --auth-token "$HACHI_TOKEN" dart-symbol-map upload "${OP[@]}" "$MAP" "$dbg"
done
cp "$WORK/map.orig" "$MAP"

# 3. releases new + finalize (commits: false → no set-commits).
cli -- "${U[@]}" releases "${OP[@]}" new "$RELEASE"
cli -- "${U[@]}" releases "${OP[@]}" finalize "$RELEASE"

# 4. Sentry Gradle plugin (io.sentry.android.gradle): upload-proguard with the
#    UUID it generated for the build.
cli -- "${U[@]}" upload-proguard "${OP[@]}" --uuid "$(python3 -I -c 'import uuid; print(uuid.uuid4())')" \
  build/app/outputs/mapping/release/mapping.txt

# 5. Re-run of the symbol upload: everything already on the server.
cli -- "${U[@]}" debug-files upload "${OP[@]}" build/debug-info

if [[ $fail -ne 0 ]]; then
  echo "FAIL: a sentry-cli command failed or printed an error / warning"
  exit 1
fi
echo "PASS: sentry_dart_plugin 3.4.0 command sequence + upload-proguard against $HACHI_URL"
