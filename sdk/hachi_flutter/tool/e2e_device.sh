#!/usr/bin/env bash
# End-to-end run of the example app on a USB Android device against a local
# `hachi serve` with throw-away databases.
#
#   sdk/hachi_flutter/tool/e2e_device.sh <adb serial> [mac port, default 18130]
#
# Phases: A online (30 events + identify + people.set, flush) → B offline
# (adb reverse removed, server stopped; 40 events stay queued) → C force-stop + restart, still
# offline (queue survives) → D server + reverse back, app back to the foreground
# (resend) → server has 70, queue empty, device columns are the device's.
#
# Needs: the hachi-dev compose stack (Postgres 18200, ClickHouse 18201/18202),
# fbuild, flutter, adb, jq, curl. Builds the debug APK if it is missing.
# KEEP=1 keeps the server, databases, app and temp dir for a look afterwards.
set -euo pipefail

SERIAL=${1:?usage: e2e_device.sh <adb serial> [port]}
PORT=${2:-18130}
DEVICE_PORT=18130 # compiled into the APK (HACHI_ENDPOINT)
KEY=${HACHI_E2E_KEY:-hk_pub_e2e000000000000000000000000025}
PKG=dev.hachi.example
DB=hachi_m25_tmp
TMP=/tmp/hachi-m25.noindex
PG_CONTAINER=hachi-dev-postgres-1
CH_HTTP=http://127.0.0.1:18201
CH_AUTH=hachi:hachi_dev_pw
EXPECT_A=30 EXPECT_D=70

ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
EXAMPLE=$ROOT/sdk/hachi_flutter/example
APK=$EXAMPLE/build/app/outputs/flutter-apk/app-debug.apk

step() { printf '\n== %s\n' "$*"; }
die() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
adb_() { adb -s "$SERIAL" "$@"; }
runas() { adb_ shell "run-as $PKG sh -c '$1'"; }
chq() { curl -sS --fail-with-body -u "$CH_AUTH" "$CH_HTTP/?database=$DB" --data-binary "$1"; }
psql_() { docker exec "$PG_CONTAINER" psql -U hachi -d "$DB" -tAc "$1"; }
server_count() { chq "SELECT count() FROM events FINAL WHERE name = 'm25_e2e'"; }
queue_files() { runas 'ls files/hachi/*/q 2>/dev/null' | tr -d '\r' || true; }
queue_records() { runas 'cat files/hachi/*/q/* 2>/dev/null' | grep -c '"t":"track"' || true; }

# wait_count <n> <seconds>: poll ClickHouse until the m25_e2e count is n.
wait_count() {
  local n
  for _ in $(seq "$2"); do
    n=$(server_count)
    [ "$n" = "$1" ] && return 0
    sleep 1
  done
  return 1
}

# app_cmd <command…>: hand a command to the running app (or the next start)
# and wait for its HACHI_E2E answer in logcat; prints the JSON.
app_cmd() {
  local nonce line
  nonce=$(date +%s%N | tail -c 9)
  runas "mkdir -p files && echo $1 $nonce ${2:-} > files/hachi_e2e_cmd"
  adb_ shell am start -n "$PKG/.MainActivity" >/dev/null 2>&1
  for _ in $(seq 60); do
    line=$(adb_ logcat -d -s flutter -T "$T0" | grep 'HACHI_E2E ' | grep "\"nonce\":\"$nonce\"" | tail -1 || true)
    if [ -n "$line" ]; then
      printf '%s\n' "${line#*HACHI_E2E }"
      return 0
    fi
    sleep 1
  done
  die "no answer from the app to '$1' (logcat tag flutter)"
}

cleanup() {
  local rc=$?
  [ "${KEEP:-0}" = 1 ] && { echo "KEEP=1: left server ($TMP), $DB, $PKG"; exit $rc; }
  step "cleanup"
  [ -n "${SERVER_PID:-}" ] && kill "$SERVER_PID" 2>/dev/null && wait "$SERVER_PID" 2>/dev/null || true
  docker exec "$PG_CONTAINER" dropdb -U hachi --if-exists --force "$DB" || true
  curl -sS -u "$CH_AUTH" "$CH_HTTP/" --data-binary "DROP DATABASE IF EXISTS $DB SYNC" || true
  adb_ reverse --remove "tcp:$DEVICE_PORT" 2>/dev/null || true
  adb_ uninstall "$PKG" >/dev/null 2>&1 || true
  rm -rf "$TMP"
  echo "removed: server, $DB (pg + ch), reverse tcp:$DEVICE_PORT, $PKG, $TMP"
  exit $rc
}

step "device $SERIAL"
[ "$(adb_ get-state 2>/dev/null)" = device ] || die "device $SERIAL not online / not authorised"
MODEL=$(adb_ shell getprop ro.product.model | tr -d '\r')
OSVER=$(adb_ shell getprop ro.build.version.release | tr -d '\r')
VERSION=$(sed -n 's/^version: *//p' "$EXAMPLE/pubspec.yaml")
echo "model=$MODEL android=$OSVER app=$VERSION"

mkdir -p "$TMP/data"
trap cleanup EXIT

if [ ! -f "$APK" ]; then
  step "build APK (not found)"
  (cd "$EXAMPLE" && fbuild nice -n 19 flutter build apk --debug --target-platform android-arm64 \
    --dart-define=HACHI_ENDPOINT=http://127.0.0.1:$DEVICE_PORT \
    --dart-define=HACHI_API_KEY=$KEY --dart-define=HACHI_E2E=true)
fi

step "build hachi"
(cd "$ROOT" && fbuild nice -n 19 go build -o "$TMP/hachi" ./cmd/hachi)

step "temp databases $DB"
docker exec "$PG_CONTAINER" dropdb -U hachi --if-exists --force "$DB"
docker exec "$PG_CONTAINER" createdb -U hachi "$DB"
curl -sS --fail-with-body -u "$CH_AUTH" "$CH_HTTP/" --data-binary "DROP DATABASE IF EXISTS $DB SYNC"
curl -sS --fail-with-body -u "$CH_AUTH" "$CH_HTTP/" --data-binary "CREATE DATABASE $DB"
export HACHI_ADDR=127.0.0.1:$PORT HACHI_DATA_DIR=$TMP/data HACHI_ENV=dev \
  HACHI_PG_DSN="postgres://hachi:hachi_dev_pw@127.0.0.1:18200/$DB?sslmode=disable" \
  HACHI_CH_DSN="clickhouse://hachi:hachi_dev_pw@127.0.0.1:18202/$DB"
"$TMP/hachi" migrate >/dev/null 2>"$TMP/migrate.log" || die "migrate: $(tail -5 "$TMP/migrate.log")"
PROJECT_ID=$("$TMP/hachi" admin project create --slug m25e2e --prefix M25E --json | jq -r .id)
echo "project id=$PROJECT_ID; the APK's key maps to it via HACHI_DEV_KEYS"

start_server() {
  HACHI_DEV_KEYS="$KEY=$PROJECT_ID" "$TMP/hachi" serve >>"$TMP/serve.log" 2>&1 &
  SERVER_PID=$!
  for _ in $(seq 60); do
    curl -sf "http://$HACHI_ADDR/readyz" >/dev/null && return 0
    kill -0 "$SERVER_PID" 2>/dev/null || die "server exited: $(tail -5 "$TMP/serve.log")"
    sleep 1
  done
  die "server not ready: $(tail -5 "$TMP/serve.log")"
}
stop_server() { kill "$SERVER_PID" && wait "$SERVER_PID" 2>/dev/null || true; SERVER_PID=; }

step "start hachi serve on $HACHI_ADDR"
start_server

step "install $APK, clear data, reverse tcp:$DEVICE_PORT → $PORT"
adb_ install -r "$APK" >/dev/null
adb_ shell pm clear "$PKG" >/dev/null
adb_ reverse "tcp:$DEVICE_PORT" "tcp:$PORT" >/dev/null
T0=$(adb_ shell date +"'%m-%d %H:%M:%S.000'" | tr -d '\r')
USER_ID=m25-device-$(date +%s)

step "A online: 10 events, identify($USER_ID), people.set, 20 events, flush"
A=$(app_cmd online "$USER_ID")
echo "app: $A"
ANON=$(jq -r .anon_id <<<"$A")
[ "$(jq -r .distinct_id <<<"$A")" = "$USER_ID" ] || die "distinct id is not $USER_ID"
wait_count $EXPECT_A 60 || die "server has $(server_count) m25_e2e events, want $EXPECT_A"
echo "server m25_e2e = $(server_count); queue files: [$(queue_files | xargs)]"

# Removing the reverse alone keeps an established keep-alive connection
# alive (seen on the first run: the batch still arrived). Stopping the server
# closes it; the phone's next connect is refused.
step "B offline: remove reverse + stop server, 40 events, flush"
adb_ reverse --remove "tcp:$DEVICE_PORT"
stop_server
echo "app: $(app_cmd offline)"
sleep 3
B_SERVER=$(server_count) B_FILES=$(queue_files | xargs) B_RECORDS=$(queue_records)
echo "server m25_e2e = $B_SERVER; queue files: [$B_FILES]; queued events = $B_RECORDS"
[ "$B_SERVER" = $EXPECT_A ] || die "server count changed while offline"
[ "$B_RECORDS" = 40 ] || die "want 40 queued events"

step "C force-stop, restart (still offline)"
adb_ shell am force-stop "$PKG"
echo "app: $(app_cmd status)"
sleep 3
C_SERVER=$(server_count) C_FILES=$(queue_files | xargs) C_RECORDS=$(queue_records)
echo "server m25_e2e = $C_SERVER; queue files: [$C_FILES]; queued events = $C_RECORDS"
[ "$C_SERVER" = $EXPECT_A ] || die "server count changed while offline"
[ "$C_RECORDS" = 40 ] || die "queue lost events across the restart"

step "D start server, restore reverse, app to background and back to the foreground"
start_server
adb_ reverse "tcp:$DEVICE_PORT" "tcp:$PORT" >/dev/null
adb_ shell am start -a android.intent.action.MAIN -c android.intent.category.HOME >/dev/null 2>&1
sleep 2
adb_ shell am start -n "$PKG/.MainActivity" >/dev/null 2>&1
if wait_count $EXPECT_D 30; then
  echo "resent by the lifecycle (no explicit flush)"
else
  echo "not resent within 30 s; explicit flush"
  echo "app: $(app_cmd flush)"
  wait_count $EXPECT_D 60 || die "server has $(server_count) m25_e2e events, want $EXPECT_D"
fi
D_FILES=$(queue_files | xargs)
echo "server m25_e2e = $(server_count); queue files: [$D_FILES]"
[ -z "$D_FILES" ] || die "queue not empty"

step "check rows"
LOG=$(adb_ logcat -d -s flutter -T "$T0" | tr -d '\r')
echo "send outcomes:"; grep -o '\[hachi\] .*' <<<"$LOG" | sed 's/^/  /' || true
grep -q '\[hachi\].*success.*rejected: [1-9]' <<<"$LOG" && die "server rejected records"
echo "distinct ids:"
chq "SELECT if(distinct_id = '$ANON', 'anon', distinct_id) AS who, count() FROM events FINAL
     WHERE name = 'm25_e2e' GROUP BY who ORDER BY who FORMAT TSV" | sed 's/^/  /'
[ "$(chq "SELECT count() FROM events FINAL WHERE name='m25_e2e' AND distinct_id='$USER_ID'")" = 60 ] ||
  die "want 60 events as $USER_ID"
ROW=$(chq "SELECT platform, os, os_version, device_model, app_version, build, environment, sdk,
                  locale, tz_offset, count() FROM events FINAL WHERE name = 'm25_e2e'
           GROUP BY ALL FORMAT JSONEachRow")
echo "device columns: $ROW"
[ "$(wc -l <<<"$ROW" | tr -d ' ')" = 1 ] || die "device columns differ between events"
want="android|Android|$OSVER|$MODEL|${VERSION%+*}|${VERSION#*+}|example"
got=$(jq -r '[.platform,.os,.os_version,.device_model,.app_version,.build,.environment]|join("|")' <<<"$ROW")
[ "$got" = "$want" ] || die "device columns: got $got, want $want"
for _ in $(seq 30); do
  [ "$(psql_ "SELECT count(*) FROM profiles WHERE distinct_id='$USER_ID'")" = 1 ] && break
  sleep 1
done
echo "pg profile: $(psql_ "SELECT props FROM profiles WHERE distinct_id='$USER_ID'")"
echo "pg alias:   $(psql_ "SELECT anon_id || ' -> ' || distinct_id FROM aliases")"
[ "$(psql_ "SELECT count(*) FROM aliases WHERE anon_id='$ANON' AND distinct_id='$USER_ID'")" = 1 ] ||
  die "alias $ANON -> $USER_ID missing"

printf '\nE2E DEVICE OK: %s → %s → %s → %s\n' $EXPECT_A "$B_SERVER" "$C_SERVER" "$(server_count)"
