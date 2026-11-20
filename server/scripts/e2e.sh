#!/usr/bin/env bash
# End-to-end run: build the server with developer tools, start it against a freshly created
# database, and walk the PRD's acceptance journeys over HTTP (server/test/e2e).
#
# Needs the local Postgres from docker-compose.local.yml (`make up`).
set -euo pipefail
cd "$(dirname "$0")/.."

ADMIN_URL=${PG_ADMIN_URL:-postgres://plantie:plantie@localhost:5464/postgres?sslmode=disable}
DB_NAME=plantie_game_e2e
PORT=${E2E_PORT:-8499}
LOG=tmp/e2e-server.log
mkdir -p tmp

step() { printf '\n== %s\n' "$*"; }

step "fresh database $DB_NAME"
psql "$ADMIN_URL" -q -v ON_ERROR_STOP=1 \
  -c "DROP DATABASE IF EXISTS $DB_NAME WITH (FORCE)" \
  -c "CREATE DATABASE $DB_NAME"

# Everything the server reads is set here, so a developer's .env cannot change the run.
export ENVIRONMENT=test
export HTTP_ADDR="127.0.0.1:$PORT"
# Same server and credentials as the admin URL, with the database name swapped.
DATABASE_URL=$(printf '%s' "$ADMIN_URL" | sed -E "s#/[^/?]+(\\?.*)?\$#/$DB_NAME\\1#")
export DATABASE_URL
export JWT_SECRET_KEY=e2e-jwt-secret-key-0123456789abcdefghij
export APP_SECRET=e2e-app-secret-0123456789abcdefghijklmn
export MAIL_DRIVER=log
export SMS_DRIVER=log
export AUTH_EMAIL_ENABLED=true
export AUTH_PHONE_ENABLED=false
export DEV_TOOLS_ENABLED=true
export DEV_TOOLS_TOKEN=e2e-dev-token
export SCHEDULER_ENABLED=false      # sweeps run only when a test asks for them
export MIGRATE_ON_START=false
export LOG_LEVEL=warn
export S3_ENDPOINT= S3_BUCKET= S3_AUTO_CREATE_BUCKET=false
export FREE_DIAGNOSES_PER_MONTH=5 MAX_DEVICES_PER_ACCOUNT=1 UNBIND_RETENTION_DAYS=30 ACCOUNT_DELETION_GRACE_DAYS=7
# The monitors are plantie's hardware: bound by id once they have reported in, and heard
# from through AWS IoT. The journeys send device messages through /dev/v1/iot/publish, which
# stands in for AWS IoT and its queue.
export DEVICE_BIND_PROOF=none DEVICE_BIND_SEEN_WITHIN=2h DEVICE_PREBIND_GRACE=10m DEVICE_OFFLINE_AFTER=2h
export AWS_IOT_TOPIC_PREFIX=plantie-e2e AWS_IOT_TELEMETRY_WORKER_ENABLED=false
# What the server sends to a monitor (the face on its screen) goes to the developer tools'
# stand-in for AWS IoT, and the journeys play the monitor. Short waits keep the run quick.
export IOT_LINK=simulated AWS_IOT_DATA_ENDPOINT=
export AWS_IOT_DISPLAY_MQTT_PUBLISHER_ENABLED=true AWS_IOT_DISPLAY_MQTT_POLL=200ms AWS_IOT_DISPLAY_ACK_TIMEOUT=60s
export AWS_IOT_BATTERY_DISPLAY_SHADOW_ENABLED=true AWS_IOT_BATTERY_DISPLAY_SHADOW_SCOPE=environment
export AWS_IOT_BATTERY_DISPLAY_SHADOW_DEVICE_IDS= AWS_IOT_BATTERY_DISPLAY_SHADOW_POLL=200ms AWS_IOT_BATTERY_DISPLAY_SHADOW_CONFIRM=1s
export OTP_RESEND_AFTER=60s OTP_TTL=10m OTP_MAX_ATTEMPTS=5 OTP_LOCK_DURATION=15m OTP_MAX_SENDS_PER_DAY=10
export ACCESS_TOKEN_TTL=30m
unset PORT

step "build (with developer tools)"
go build -tags devtools -o tmp/server-e2e ./cmd/server

step "migrate and seed"
./tmp/server-e2e migrate up >/dev/null
./tmp/server-e2e seed >/dev/null

step "start server on $HTTP_ADDR"
./tmp/server-e2e serve >"$LOG" 2>&1 &
SERVER_PID=$!
cleanup() {
  kill "$SERVER_PID" 2>/dev/null || true
  wait "$SERVER_PID" 2>/dev/null || true
}
trap cleanup EXIT

BASE="http://$HTTP_ADDR"
for _ in $(seq 1 50); do
  if curl -fsS "$BASE/readyz" >/dev/null 2>&1; then break; fi
  if ! kill -0 "$SERVER_PID" 2>/dev/null; then echo "server exited; log:"; cat "$LOG"; exit 1; fi
  sleep 0.2
done
curl -fsS "$BASE/readyz" >/dev/null || { echo "server did not become ready; log:"; cat "$LOG"; exit 1; }

step "run the journeys"
if ! E2E_BASE_URL="$BASE" E2E_DEV_TOKEN="$DEV_TOOLS_TOKEN" go test -tags "devtools e2e" -count=1 -p 1 -v ./test/e2e/... ; then
  echo; echo "server log ($LOG):"; tail -n 40 "$LOG"
  exit 1
fi

printf '\nEND-TO-END JOURNEYS PASSED\n'
