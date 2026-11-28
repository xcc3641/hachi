#!/usr/bin/env bash
# Ported from crashlite dartsym/scripts/compare.sh @7ce0ebf (author: Hugo). MIT, see LICENSE.
# Diff dartsym (Go) against package:native_stack_traces 0.7.1 on every testdata case.
# Needs: go, dart. Usage: scripts/compare.sh
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/nst"
printf 'name: nst_runner\nenvironment:\n  sdk: ^3.0.0\ndependencies:\n  native_stack_traces: 0.7.1\n' > "$tmp/nst/pubspec.yaml"
(cd "$tmp/nst" && dart pub get >/dev/null)
go build -o "$tmp/dartsym" ./cmd/dartsym
status=0
for c in android:android_arm64_stack.txt android:android_synthetic_stack.txt ios:ios_synthetic_stack.txt; do
  plat=${c%%:*}; stack=testdata/${c#*:}
  gunzip -c "testdata/app.$plat-arm64.symbols.gz" > "$tmp/$plat.symbols"
  (cd "$tmp/nst" && dart run native_stack_traces:decode translate -d "$tmp/$plat.symbols" -i "$OLDPWD/$stack") > "$tmp/ref.out"
  "$tmp/dartsym" -d "$tmp/$plat.symbols" -i "$stack" > "$tmp/go.out"
  if diff -q "$tmp/ref.out" "$tmp/go.out" >/dev/null; then
    echo "PASS $stack ($(grep -c '^#\| #' "$tmp/go.out") symbolic frames)"
  else
    echo "FAIL $stack"; diff "$tmp/ref.out" "$tmp/go.out" | head -20; status=1
  fi
done
exit $status
