#!/usr/bin/env bash
# Walks the core loop against a running test environment, the way the simulator does it:
# sign-in with a code, a virtual monitor, binding, a reading, the home screen, the monitor's
# face with its acknowledgement, a diagnosis, a profile picture.
#
#   infra/gcp/smoke.sh <api base url> <tester key>
#   TESTER_KEY=... IAM_TOKEN="$(gcloud auth print-identity-token)" infra/gcp/smoke.sh <api base url>
#
# IAM_TOKEN is only needed while the service is not public yet. The run creates one account
# and one virtual monitor and leaves them there; it does not move the clock or reset anything.
set -euo pipefail

BASE="${1:?usage: infra/gcp/smoke.sh <api base url> [tester key]}"
BASE="${BASE%/}"
KEY="${2:-${TESTER_KEY:?give the tester key as the second argument or in TESTER_KEY}}"
IAM_HEADER="X-Smoke: 1"
[[ -n "${IAM_TOKEN:-}" ]] && IAM_HEADER="X-Serverless-Authorization: Bearer ${IAM_TOKEN}"
TOKEN=""

step() { printf '%-44s ' "$1"; }
ok() { echo "ok  $*"; }
fail() { echo "FAILED  $*" >&2; exit 1; }

# call METHOD PATH [JSON]: prints the response body, fails on a status of 400 or above.
call() {
  local method="$1" path="$2" body="${3:-}" out status
  local -a args=(-sS --max-time 40 -X "$method" -H "$IAM_HEADER" -H "X-Dev-Token: $KEY" -H "Accept-Language: en" -w '\n%{http_code}')
  # A retry of the same tap must not use the monthly allowance twice.
  [[ "$path" == /api/v1/diagnoses ]] && args+=(-H "Idempotency-Key: smoke-$(date +%s)-$RANDOM")
  [[ -n "$TOKEN" && "$path" == /api/* ]] && args+=(-H "Authorization: Bearer $TOKEN")
  [[ -n "$body" ]] && args+=(-H 'Content-Type: application/json' -d "$body")
  out="$(curl "${args[@]}" "$BASE$path")" || fail "$method $path: no answer"
  status="${out##*$'\n'}"
  out="${out%$'\n'*}"
  [[ "$status" -lt 400 ]] || fail "$method $path: status $status: ${out:0:300}"
  printf '%s' "$out"
}

step "server is up and migrated"
ready="$(call GET /readyz)"
[[ "$(jq -r .status <<<"$ready")" == "ready" ]] && ok "build $(jq -r '.version // "unknown"' <<<"$ready")"
step "configuration and languages"
locales="$(call GET /api/v1/app/config | jq '.locales | length')"
[[ "$locales" == 5 ]] && ok "$locales languages"

step "sign in with a code"
email="smoke-$(date +%s)-$RANDOM@example.test"
challenge="$(call POST /api/v1/auth/code "{\"channel\":\"email\",\"identifier\":\"$email\"}" | jq -r .challenge_id)"
code="$(call GET "/dev/v1/outbox?to=$email" | jq -r '.items[0].code')"
TOKEN="$(call POST /api/v1/auth/verify "{\"challenge_id\":\"$challenge\",\"code\":\"$code\"}" | jq -r .tokens.access_token)"
[[ -n "$TOKEN" && "$TOKEN" != null ]] && ok "$email"

step "a virtual monitor joins and is bound"
serial="$(call POST /dev/v1/devices '{}' | jq -r '.items[0].serial')"
now="$(call GET /dev/v1/state | jq -r '.server_time | fromdateiso8601')"
call POST /dev/v1/iot/publish "{\"id\":\"$serial\",\"type\":\"state_sync\",\"ts\":$now,\"boot_id\":\"smoke\",\"communication_mode\":\"NORMAL_5M\",\"power_mode\":\"active\",\"reason\":\"startup\"}" >/dev/null
bind="$(call POST /api/v1/devices "{\"serial\":\"$serial\"}")"
plant="$(jq -r .plant.id <<<"$bind")"
[[ "$(jq -r .points_awarded <<<"$bind")" == 100 ]] && ok "$serial, +100 points"

step "a reading from a dry pot"
face="PE-SMOKE$RANDOM"
now="$(call GET /dev/v1/state | jq -r '.server_time | fromdateiso8601')"
packet="{\"id\":\"$serial\",\"type\":\"telemetry_batch\",\"ts\":$now,\"boot_id\":\"smoke\",\"packet_id\":\"smoke-$now\",\"packet_seq\":1,\"communication_mode\":\"NORMAL_5M\",\"power_mode\":\"active\",\"battery\":90,\"hardware_version\":\"T5-1.2\",\"software_version\":\"2.1.4\",\"sub_device\":{\"id\":\"$face\",\"mac\":\"AA:BB:CC:DD:EE:FF\",\"battery\":80,\"software_version\":\"1.0.3\"},\"records\":[{\"sample_seq\":1,\"sampled_at\":$now,\"params\":{\"temperature\":24.1,\"humidity\":60,\"light\":900,\"soil\":{\"humidity\":9}}}]}"
[[ "$(call POST /dev/v1/iot/publish "$packet" | jq -r .result)" == stored ]] && ok

step "the home screen"
home="$(call GET /api/v1/home)"
mood="$(jq -r .mood.code <<<"$home")"
[[ "$mood" == thirsty && "$(jq -r .device.online <<<"$home")" == true ]] && ok "mood $mood, monitor online"

step "the monitor's face"
shown="$(jq -r '.device.display.code' <<<"$home")"
state="$(call GET "/dev/v1/iot/monitors/$serial")"
command="$(jq -c '.messages[-1].payload' <<<"$state")"
[[ "$shown" == "$mood" && "$(jq -r .emoji <<<"$command")" == "$mood" ]] || fail "display $shown, message $command"
ack="$(jq -c --argjson ts "$now" '{schema_version:"t5.display-ack.v1", type:"display_ack", id:.device_id, binding_epoch, revision, sub_device_id, status:"gatt_written", ts:$ts, error_code:null}' <<<"$command")"
[[ "$(call POST /dev/v1/iot/display-ack "$ack" | jq -r .result)" == succeeded ]] && ok "sent $(jq -r .ble_command <<<"$command"), acknowledged"

step "history and a diagnosis"
buckets="$(call GET "/api/v1/plants/$plant/history?range=24h" | jq '.buckets | length')"
score="$(call POST /api/v1/diagnoses "{\"plant_id\":\"$plant\"}" | jq -r .score)"
[[ "$buckets" -gt 0 && "$score" != null ]] && ok "$buckets buckets, score $score"

step "a profile picture (object storage)"
picture="$(mktemp)"
# A 64x64 green PNG.
printf '%s' 'iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAIAAAAlC+aJAAAAT0lEQVR42u3PQQkAAAgEsMtpEoMZ0Ai+hcEKLD31WgQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQELguHEGFpmPolpQAAAABJRU5ErkJggg==' | base64 --decode > "$picture"
status="$(curl -sS --max-time 40 -o "$picture.out" -w '%{http_code}' -X PUT -H "$IAM_HEADER" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: image/png' --data-binary "@$picture" "$BASE/api/v1/me/avatar")"
[[ "$status" == 200 ]] || fail "not stored: status $status: $(head -c 200 "$picture.out")"
shown="$(jq -r '.user.avatar_url // empty' "$picture.out")"
rm -f "$picture" "$picture.out"
[[ -n "$shown" ]] || fail "stored, but the account has no avatar_url"
# The address the app would load it from must answer with a picture.
fetched="$(curl -sS --max-time 40 -o /dev/null -w '%{http_code} %{content_type}' -H "$IAM_HEADER" "$shown")"
[[ "$fetched" == "200 image/jpeg" ]] || fail "stored, but $shown answers $fetched"
ok "stored and served"

echo
echo "SMOKE TEST PASSED against $BASE"
