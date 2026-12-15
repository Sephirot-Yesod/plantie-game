<!-- plantemoji API guide, written on 2026-11-20. Edit this Markdown file: it is the source. The diagram under "Binding a monitor" is a table here. The PDF beside this file has the picture; it is a snapshot of the same text and does not follow changes made here. -->

# plantemoji API guide

Nov 20, 2026 · @Max

The plantemoji API is live for testing, with 34 operations that cover sign-in, binding a monitor, readings, the emoji status and diagnosis. This guide is what the app needs to call it; field-level detail is in the machine-readable contract linked below.

## Start here

| What | Where |
| --- | --- |
| Base URL | `https://plantie-game-dev-server-441712149570.asia-southeast1.run.app/api/v1` |
| Contract (OpenAPI 3.0) | [openapi.json](https://plantie-game-dev-server-441712149570.asia-southeast1.run.app/api/v1/openapi.json) on the same host. Import it into Postman, or generate a client from it. |
| Web simulator | [plantie-game-dev-web](https://plantie-game-dev-web-441712149570.asia-southeast1.run.app): a working client of this API, with virtual monitors. |
| Which build is running | `GET /readyz` on the host (outside `/api/v1`) answers `{"status":"ready","version":"..."}`. |

This is a **test environment**. Monitors are simulated, data can be wiped at any time, and there is no production environment yet.

This version covers the core loop: sign-in by e-mail code, one monitor per account, live readings and history, the emoji status, diagnosis with five free reports a month, the profile, the points balance, and all text in five languages (en, de, fr, es, zh). The shop, subscriptions and push notifications are not built; see the last section.

The contract is the source of truth for field names and types. For Swift, [swift-openapi-generator](https://github.com/apple/swift-openapi-generator) reads it as it is; for TypeScript, `openapi-typescript` does (the simulator uses it).

## First calls

Three calls take you from nothing to a signed-in session. They were run against the live server on 2026-11-20.

```bash
API=https://plantie-game-dev-server-441712149570.asia-southeast1.run.app/api/v1

# 1. Ask for a sign-in code. It is e-mailed to the address.
curl -s -X POST $API/auth/code -H 'Content-Type: application/json' \
  -d '{"channel":"email","identifier":"you@yourcompany.com"}'
# {"challenge_id":"c6239d75-c73b-4e70-ab40-3a91ed116baa","channel":"email","expires_in_s":600,"resend_after_s":60}

# 2. Exchange the six-digit code for tokens. The first time, this creates the account.
curl -s -X POST $API/auth/verify -H 'Content-Type: application/json' \
  -d '{"challenge_id":"<challenge_id>","code":"<code>"}'
# {"tokens":{"access_token":"...","refresh_token":"...","expires_in_s":1800,"token_type":"Bearer"},"user":{...},"is_new_user":true}

# 3. Read the home screen.
curl -s $API/home -H 'Authorization: Bearer <access_token>'
# {"binding_state":"unbound", ...}
```

`binding_state` stays `unbound` until a monitor is bound. To get a monitor without hardware, see *Testing without hardware*; with its serial, `POST /devices {"serial":"..."}` binds it and `GET /home` then carries readings.

The code e-mail comes from `noreply@plart.art`. If it does not arrive, the code can be read in the simulator with the tester key.

## Rules for every request

| Topic | Rule |
| --- | --- |
| Format | JSON in and out, `snake_case`. Ids are UUID strings. |
| Sign-in | `Authorization: Bearer <access_token>` on every call marked "token" in the endpoint table. |
| Install id | Send `X-Installation-Id: <uuid>` on every request. The app creates the UUID at first launch and keeps it. |
| Language | `?lang=` wins, then `Accept-Language`, then the account's language, then English. Send `Accept-Language` with the in-app language on every request. Regional tags work (`de-AT` gives German). |
| Missing values | A field with no value is absent. The API never sends `null`. Arrays are always present. When you re-fetch an object, replace your copy; do not merge. |
| Timestamps | UTC with whole seconds: `2026-11-20T06:03:47Z`. |
| Units | Temperature in °C, humidity and soil moisture in %, always. `temperature_unit` is a display preference: convert numbers in the app. Sentences the server writes already use the account's unit. |
| Open sets | Strings such as `mood.code`, `verdict` or `signal` may gain new values. Treat a value you do not know as "other". |
| Lists | `?limit=` (max 100) and `?cursor=`. The answer is `{"items": [...], "next_cursor": "..."}`. No `next_cursor` means the end. Cursors are opaque. |
| Not yours | Anything that is not the caller's answers `404 not_found`, the same as something that does not exist. |
| Retries | `GET`, `PUT`, `PATCH` and `DELETE` are safe to repeat. `POST /diagnoses` needs an `Idempotency-Key` header. |
| Text you send | One line: line breaks and tabs are refused with `422`. Lengths count Unicode code points. Trim before sending. |
| Body size | 1 MB; 5 MB for a profile picture. Larger answers `413 payload_too_large`. |
| Request id | Every response has `X-Request-Id`. Quote it in bug reports. |
| Browsers | The server sends CORS headers only to origins on its allow-list, which is empty today. A web app on another origin must ask the backend owner to add its origin. Native apps are not affected. |

### Errors

Every failure, from any layer, has this shape:

```json
{
  "code": "otp_incorrect",
  "detail": "That code is not correct. Attempts left: 4.",
  "params": { "attempts_left": 4 },
  "request_id": "01a1f78d-ca80-73e0-8c26-0466ee331743"
}
```

- Branch on `code`. Codes are never renamed; new ones may appear, so handle an unknown code as a generic failure.
- `detail` is already in the request's language and can be shown to the user.
- `params` carries the values that belong to the code. It is absent when there are none.
- `422 invalid_request` lists what is wrong in `params.fields`, each with `in`, `field` and `message`.
- `429` answers carry `params.retry_after_s` and a `Retry-After` header.

## Sessions

Sign-in has no password: the user gets a six-digit code by e-mail. `GET /app/config` says which methods are on; phone sign-in is off.

| Call | Body | Answer |
| --- | --- | --- |
| `POST /auth/code` | `{"channel":"email","identifier":"a@b.co"}` | `challenge_id`, `expires_in_s` (600), `resend_after_s` (60) |
| `POST /auth/verify` | `{"challenge_id":"...","code":"123456"}` | `tokens`, `user`, `is_new_user` |
| `POST /auth/refresh` | `{"refresh_token":"..."}` | `access_token`, `refresh_token`, `expires_in_s` |
| `POST /auth/logout` | none, with the token | `204` |

- The first successful verification creates the account. `/auth/code` answers the same whether or not an account exists.
- A new code is possible after 60 seconds (`otp_cooldown` before that). A resend invalidates the previous code.
- Five wrong codes lock the address for 15 minutes (`otp_locked`). At most ten codes a day (`otp_daily_limit`).
- A new account takes its language and time zone from the install, so call `PUT /installations/{id}` before sign-in.

### Tokens

`access_token` lasts 30 minutes. `refresh_token` changes on every refresh: store the new one each time, in the Keychain on iOS.

| Answer | What the app does |
| --- | --- |
| `401 token_expired` | Refresh once, then repeat the call. Calls that fail at the same moment must share one refresh. |
| `401 session_revoked` or `refresh_token_invalid` | The session is over. Drop the tokens and show sign-in. |
| `401 unauthorized` | No token, or one the server cannot read. If a token was sent, refresh once and repeat; if it is `unauthorized` again, show sign-in. |

- If the app dies after a refresh answered but before storing it, retry with the old refresh token within 60 seconds: the server returns the same new tokens.
- Using an older refresh token after that ends the session.
- Membership, role and language are never read from the token. They apply the moment they change.
- `POST /auth/logout` ends the session and detaches the install from the account.

While an account is waiting to be deleted, its session works only for `GET /me`, `DELETE /me/deletion`, `POST /auth/logout` and `PUT /installations/{id}`. Everything else answers `403 account_pending_deletion`.

## Binding a monitor

One call binds a monitor: `POST /devices` with its serial. The table shows what happens around that call.

**The app binds the monitor by serial; readings never pass through the phone.**

| Phase | What happens | From → to | A call in this guide? |
| --- | --- | --- | --- |
| Set-up | Bluetooth: Wi-Fi set-up, the app reads the serial | App → Monitor | No |
| Set-up | The monitor joins Wi-Fi and reports in | Monitor → plantemoji API | No |
| Binding | `POST /auth/code`, then `POST /auth/verify` | App → plantemoji API | Yes |
| Binding | **`POST /devices` with the serial** | App → plantemoji API | Yes |
| Binding | `200`: device, plant, +100 points | plantemoji API → App | Yes |
| In use | A reading every 5 minutes | Monitor → plantemoji API | No |
| In use | `GET /home`, every `refresh_after_s` seconds | App → plantemoji API | Yes |
| In use | The face, while the monitor is plugged in | plantemoji API → Monitor | No |
| In use | Bluetooth: the app writes `display.ble_command` while the monitor runs on battery | App → Monitor | No |

Read it top to bottom. "Yes" marks the calls from this guide; the other steps are Bluetooth, or the monitor talking to the cloud by itself.

- `serial` is the monitor's device id, for example `Plantiemoji-000042`. The app learns it during Bluetooth set-up, which is the hardware's own protocol and not part of this API.
- The server binds only a monitor it has heard from in the last two hours. `403 bind_proof_invalid` means it never heard from this serial; `409 device_not_seen` means the monitor has been silent too long. Let the user check power and Wi-Fi, then try again.
- `409 device_bound_elsewhere`: the monitor belongs to another account and must be unbound there. `409 device_limit_reached`: this version allows one monitor per account.
- `429 rate_limited` comes after 20 attempts an hour per account, or 10 per serial.
- Binding the monitor you already have answers `already_bound: true`. `points_awarded` is 100 on an account's first bind with a monitor that never earned the bonus, otherwise 0.
- A plant named "My plant" is created with the binding.
- The app never uploads readings. The first values usually appear within five minutes of binding.
- `DELETE /devices/{device_id}` unbinds. From that moment the plant's readings and reports cannot be read. Binding the same monitor to the same account within 30 days brings them back; another account never sees them.

### The face

The monitor carries a small detachable screen, the face. `device.display` says what it should show now.

- Its fields are `face_id`, `epoch`, `revision`, `code` (the same value as `mood.code`), `emoji`, `ble_command` and `power_mode`.
- `power_mode` is `active` when the monitor is plugged in. The server then sends the face to the monitor itself, and the app has nothing to do.
- `power_mode` is `battery` when the monitor sleeps between reports. When the app is near it, it can write `ble_command` to the face over Bluetooth, once per `epoch` and `revision`.
- `display` is absent when the monitor reports no face, or has not sent a usable reading since it was bound.

## Endpoints

All 34 operations, with paths relative to the base URL. "Token" means the `Authorization: Bearer` header.

| Area | Method and path | Sign-in | What it does |
| --- | --- | --- | --- |
| Start-up | `GET /app/config` | none | Minimum app version, languages, sign-in methods, and `limits`: the numbers the app shows or enforces |
| Start-up | `GET /i18n/locales` | none | Languages, each with the version of its text bundle |
| Start-up | `GET /i18n/bundles/{locale}` | none | All UI strings of one language; `If-None-Match` gives `304` when unchanged |
| Start-up | `PUT /installations/{installation_id}` | optional | Register or update the install: platform, app version, locale, time zone |
| Sign-in | `POST /auth/code` | none | Send a sign-in code |
| Sign-in | `POST /auth/verify` | none | Exchange the code for tokens; creates the account on first use |
| Sign-in | `POST /auth/refresh` | refresh token | New access token; the refresh token changes |
| Sign-in | `POST /auth/logout` | token | End the session |
| Account | `GET /me` | token | Account, membership, points balance, diagnosis allowance |
| Account | `PATCH /me` | token | Change nickname, language, temperature unit, time zone |
| Account | `PUT /me/avatar` | token | Upload a profile picture: JPEG or PNG bytes as the body |
| Account | `DELETE /me/avatar` | token | Remove the profile picture |
| Account | `POST /me/deletion` | token | Ask for the account to be deleted |
| Account | `DELETE /me/deletion` | token | Withdraw that request |
| Account | `GET /points` | token | Points balance and history |
| Home | `GET /home` | token | Everything the main screen needs, in one call |
| Monitor | `GET /devices` | token | Monitors bound to the account |
| Monitor | `POST /devices` | token | Bind a monitor by its serial |
| Monitor | `GET /devices/{device_id}` | token | One monitor |
| Monitor | `PATCH /devices/{device_id}` | token | Rename it; set the wanted reporting interval |
| Monitor | `DELETE /devices/{device_id}` | token | Unbind it |
| Plant | `GET /plants` | token | Plants of the account |
| Plant | `GET /plants/{plant_id}` | token | One plant |
| Plant | `PATCH /plants/{plant_id}` | token | Change name, location, plant type, watering reminder |
| Plant | `GET /plants/{plant_id}/history` | token | Chart data for `range=24h`, `7d` or `30d` |
| Plant | `GET /plants/{plant_id}/readings` | token | Recent readings, newest first |
| Plant | `GET /species` | token | Search plant types with `?q=` |
| Plant | `GET /species/{species_key}` | token | One plant type |
| Diagnosis | `GET /diagnosis-quota` | token | Free allowance for the current month |
| Diagnosis | `POST /diagnoses` | token | Make a report; needs an `Idempotency-Key` header |
| Diagnosis | `GET /diagnoses` | token | Past reports, newest first |
| Diagnosis | `GET /diagnoses/{diagnosis_id}` | token | One report, in the request's language |
| Upload | `POST /devices/{device_id}/readings` | token | The app uploads readings for a monitor. Not used with the current monitor. |
| Upload | `POST /ingest/devices/{serial}/readings` | `X-Device-Key` | A monitor uploads by itself. Not used with the current monitor. |

### At launch

1. `GET /app/config`. Read `limits` from here instead of hard-coding them: free diagnoses per month, device name length, reporting intervals, the offline threshold, picture size.
2. `GET /i18n/bundles/{locale}` with `If-None-Match: <stored ETag>`. `304` means unchanged. Keep the bundle on disk; placeholders look like `{name}`. A missing translation carries the English text, so no key is ever missing.
3. `PUT /installations/{installation_id}`, once per launch, signed in or not, with `platform` (`ios` or `web`), `app_version`, `locale` and `timezone`. An expired token is ignored here, so this call cannot tell whether a token still works.
4. If signed in: `GET /home`. `binding_state` decides between onboarding (`unbound`) and the home screen (`bound`).

### Home

- Call `GET /home` again after `refresh_after_s` seconds while in the foreground, and on pull-to-refresh. Cache the last answer for cold starts.
- `device.online` turns false when no reading arrived for two hours. `mood.state` is then `offline`: keep showing the last values with an offline mark.
- `metrics` holds the three gauges: `value`, `level`, a `label` in the request's language, and the `range` the value was judged by.
- The ideal range for air humidity depends on the temperature of the reading. Show the range that comes with the reading; do not cache it per plant type.
- `mood.code` is one of `happy`, `thirsty`, `drowned`, `hot`, `cold`, `frozen`, `dry`, `stuffy`, `doze_off`, `hibernation`, `peaceful` today. `mood.emoji` is a fallback when the app has no artwork for a code.

### History and readings

- `GET /plants/{plant_id}/history?range=24h` returns `buckets` of 10 minutes; `7d` gives hours and `30d` calendar days. Each bucket has the average, minimum and maximum per metric; `stats` covers the whole range. Buckets without data are left out.
- `&tz=Europe/Berlin` sets the time zone for the bucket edges. Without it the account's zone is used.
- `GET /plants/{plant_id}/readings?after=<measured_at of your newest>` returns only what is new.

### Plant and plant type

- A plant named "My plant" with the generic type is created when a monitor is bound.
- `PATCH /plants/{plant_id}` takes `name` (1 to 30 characters), `location` (up to 30), `species_key`, `watering_reminder_enabled` and `watering_reminder_time` (`"09:00"`, local time).
- There are about 1,100 plant types, so the picker is a search box: `GET /species?q=monst` returns a page of matches (30 by default). Without `q` the list starts with the generic type.
- Show a type's `name`. `rank` is `species`, `genus` (less precise numbers) or `generic`.

### Diagnosis

- Create one `Idempotency-Key` (any unique string of 8 to 100 characters, such as a UUID) per tap and reuse it for retries of that tap. A retry returns the same report and does not use the allowance twice.
- `402 diagnosis_quota_exhausted` means the five free reports of the month are used: show the subscription prompt. `params.resets_at` says when the allowance returns.
- `409 device_offline`: the monitor has not reported for two hours. `409 no_readings`: there is no reading yet.
- A report has `score`, `verdict`, `summary`, four `dimensions`, `tips`, a seven-day `care_plan` and `expert`. `expert.locked` is true for non-members; old reports unlock when the user becomes a member.
- `GET /diagnoses` and `GET /diagnoses/{diagnosis_id}` never use the allowance.

### Profile and account deletion

- `PATCH /me` takes `nickname` (up to 30 characters; empty clears it), `language`, `temperature_unit` (`celsius` or `fahrenheit`) and `timezone`. Update `timezone` when the phone's zone changes.
- `PUT /me/avatar`: send the image bytes as the body with `Content-Type: image/jpeg` or `image/png`. The answer carries `user.avatar_url`, which loads without a token.
- `POST /me/deletion` unbinds the monitor and ends all sessions, this one too. The account is erased after `purge_after` (seven days). Until then the owner can sign in again and withdraw with `DELETE /me/deletion`.

## Example answers

These are real answers from the server, shortened only where noted. Field order in JSON carries no meaning.

### A session: `POST /auth/verify`

`nickname` and `avatar_url` are absent from `user` until they are set.

```json
{
  "is_new_user": true,
  "tokens": {
    "access_token": "eyJhbGciOiJIUzI1NiIs...",
    "refresh_token": "rt_01a1f78d-...",
    "expires_in_s": 1800,
    "token_type": "Bearer"
  },
  "user": {
    "id": "01a1f78d-ca98-7e53-9608-e8379c41d8fe",
    "email": "ada@example.test",
    "language": "en",
    "temperature_unit": "celsius",
    "timezone": "Europe/Berlin",
    "role": "user",
    "status": "active",
    "created_at": "2026-11-20T06:03:47Z"
  }
}
```

### A bind: `POST /devices`

`online` is false and there is no `last_seen_at` until the first reading arrives under the new owner.

```json
{
  "already_bound": false,
  "points_awarded": 100,
  "points_balance": 100,
  "device": {
    "id": "01a1f78d-caca-7a41-8ff4-03c673168ae7",
    "serial": "PEM53FFL2SH3Y",
    "name": "My monitor",
    "model": "Monitor Pro",
    "ble_name": "plantemoji_SH3Y",
    "firmware_version": "2.1.4",
    "firmware_update_available": false,
    "online": false,
    "signal": "unknown",
    "report_interval_min": 10,
    "bound_at": "2026-11-20T06:03:47Z",
    "plant_id": "01a1f78d-caf7-7182-b236-d717e81aafc6"
  },
  "plant": {
    "id": "01a1f78d-caf7-7182-b236-d717e81aafc6",
    "name": "My plant",
    "species_key": "generic",
    "species_name": "Other / not sure",
    "device_id": "01a1f78d-caca-7a41-8ff4-03c673168ae7",
    "watering_reminder": {"enabled": true, "next_at": "2026-11-20T08:00:00Z", "time_local": "09:00"},
    "created_at": "2026-11-20T06:03:47Z"
  }
}
```

### The home screen: `GET /home`

For an account without a monitor, `binding_state` is `unbound`, `metrics` is empty, and `device`, `plant`, `latest_reading` and `mood` are absent.

```json
{
  "binding_state": "bound",
  "server_time": "2026-11-20T06:03:47Z",
  "refresh_after_s": 600,
  "device": {
    "id": "01a1f78d-caca-7a41-8ff4-03c673168ae7",
    "serial": "PEM53FFL2SH3Y",
    "name": "My monitor",
    "model": "T5-1.2",
    "online": true,
    "last_seen_at": "2026-11-20T06:03:47Z",
    "battery_pct": 86,
    "signal": "unknown",
    "firmware_version": "2.1.4",
    "firmware_update_available": false,
    "report_interval_min": 10,
    "reported_interval_min": 5,
    "bound_at": "2026-11-20T06:03:47Z",
    "plant_id": "01a1f78d-caf7-7182-b236-d717e81aafc6",
    "display": {
      "face_id": "PE-1B5F244A",
      "epoch": "01a1f78d-cb1b-7207-a342-f41aef68cc01",
      "revision": 1,
      "code": "thirsty",
      "emoji": "🥺",
      "ble_command": "emoji-thirsty.gif",
      "power_mode": "battery",
      "updated_at": "2026-11-20T06:03:47Z"
    }
  },
  "plant": {
    "id": "01a1f78d-caf7-7182-b236-d717e81aafc6",
    "name": "My plant",
    "species_key": "generic",
    "species_name": "Other / not sure",
    "device_id": "01a1f78d-caca-7a41-8ff4-03c673168ae7",
    "last_reading_at": "2026-11-20T06:03:47Z",
    "watering_reminder": {"enabled": true, "next_at": "2026-11-20T08:00:00Z", "time_local": "09:00"},
    "created_at": "2026-11-20T06:03:47Z"
  },
  "latest_reading": {
    "measured_at": "2026-11-20T06:03:47Z",
    "temperature_c": 24.1,
    "humidity_pct": 58,
    "soil_moisture_pct": 12,
    "light_lux": 900
  },
  "mood": {"code": "thirsty", "emoji": "🥺", "title": "Thirsty", "severity": "critical", "state": "ok"},
  "metrics": [
    {
      "key": "temperature",
      "name": "Temperature",
      "unit": "celsius",
      "value": 24.1,
      "level": "ideal",
      "label": "Good",
      "range": {"min": 5, "ideal_min": 15, "ideal_max": 32, "max": 38}
    },
    {
      "key": "humidity",
      "name": "Air humidity",
      "unit": "percent",
      "value": 58,
      "level": "ideal",
      "label": "Good",
      "range": {"min": 27, "ideal_min": 53, "ideal_max": 87, "max": 92}
    },
    {
      "key": "soil_moisture",
      "name": "Soil moisture",
      "unit": "percent",
      "value": 12,
      "level": "critical_low",
      "label": "Very dry · water now",
      "range": {"min": 15, "ideal_min": 30, "ideal_max": 60, "max": 80}
    }
  ],
  "diagnosis_quota": {
    "limit": 5,
    "used": 0,
    "remaining": 5,
    "unlimited": false,
    "period": "2026-11",
    "resets_at": "2026-11-30T23:00:00Z"
  },
  "membership": {"is_vip": false, "sources": [], "tier": "free"},
  "points_balance": 100
}
```

### A report: `POST /diagnoses`

`care_plan` has seven days; two are shown. Numbers stay in °C, while sentences use the account's unit, here Fahrenheit.

```json
{
  "id": "01a1f78d-cb8b-77ac-952f-3bab69435524",
  "plant_id": "01a1f78d-caf7-7182-b236-d717e81aafc6",
  "plant_name": "Monty",
  "species_key": "monstera_deliciosa",
  "species_name": "Swiss Cheese Plant",
  "created_at": "2026-11-20T06:03:47Z",
  "score": 47,
  "verdict": "at_risk",
  "verdict_text": "At risk · act now",
  "summary": "Monty is under stress. Follow the steps below today.",
  "confidence": "low",
  "confidence_note": "Based on limited data so far (readings: 1). Run it again after a day of monitoring for a fuller picture.",
  "charged": true,
  "dimensions": [
    {
      "key": "temperature",
      "name": "Temperature",
      "status": "ideal",
      "status_text": "Good",
      "score": 100,
      "value": 24.1,
      "unit": "celsius",
      "text": "75°F — comfortable. It stayed in the ideal range (70°F–84°F) 100% of the time."
    },
    {
      "key": "humidity",
      "name": "Air humidity",
      "status": "low",
      "status_text": "Dry air",
      "score": 60,
      "value": 58,
      "unit": "percent",
      "text": "58% is a bit dry. Misting or a tray of water nearby will help (ideal 63–80%)."
    },
    {
      "key": "soil_moisture",
      "name": "Soil moisture",
      "status": "critical_low",
      "status_text": "Very dry · water now",
      "score": 0,
      "value": 12,
      "unit": "percent",
      "text": "12% — very dry. Water now."
    },
    {
      "key": "light",
      "name": "Light",
      "status": "not_measured",
      "status_text": "Not measured",
      "text": "This monitor has no light sensor."
    }
  ],
  "tips": [
    "Water thoroughly today, until water runs out of the drainage holes.",
    "Mist the leaves or place a tray of water nearby to raise the humidity.",
    "Leave the monitor in place for a few days to get more accurate advice."
  ],
  "care_plan": [
    {"date": "2026-11-20", "day": 1, "tasks": ["Water the plant"]},
    {"date": "2026-11-21", "day": 2, "tasks": ["Mist the leaves"]}
  ],
  "expert": {"locked": true, "sections": []}
}
```

### Two errors

The sixth free report of the month, `402`:

```json
{
  "code": "diagnosis_quota_exhausted",
  "detail": "You have used this month's free diagnoses (5). Subscribe for unlimited diagnoses.",
  "params": {"limit": 5, "resets_at": "2026-11-30T23:00:00Z", "used": 5},
  "request_id": "01a1f78d-cbd3-7923-8821-704d24412946"
}
```

A request with two bad fields, `422`:

```json
{
  "code": "invalid_request",
  "detail": "Some of the information sent is not valid.",
  "params": {
    "fields": [
      {"in": "body", "field": "name", "message": "minimum string length is 1"},
      {
        "in": "body",
        "field": "report_interval_min",
        "message": "value is not one of the allowed values [10,30,60]"
      }
    ]
  },
  "request_id": "01a1f78d-cb43-79cb-adbd-b9c4c7515021"
}
```

## Error codes

The server has 36 codes an app can receive. Each has a `detail` text in all five languages.

| Code | Status | Meaning | What the app does |
| --- | --- | --- | --- |
| `invalid_request` | 422 | A parameter or body field is wrong; `params.fields` lists them | Fix the request |
| `malformed_request` | 400 | The body is not readable JSON | Fix the request |
| `unsupported_media_type` | 415 | Wrong `Content-Type` | Fix the request |
| `method_not_allowed` | 405 | Wrong method for the path | Fix the request |
| `payload_too_large` | 413 | Body over the limit; `params.max_bytes` | Shrink the picture |
| `unauthorized` | 401 | No token, or one the server cannot read | Refresh once, then sign in again |
| `token_expired` | 401 | The access token expired | Refresh, then repeat the call |
| `session_revoked` | 401 | The session was ended | Drop the tokens, show sign-in |
| `refresh_token_invalid` | 401 | Refresh token unknown, expired or used twice | Drop the tokens, show sign-in |
| `forbidden` | 403 | Not allowed | Show `detail` |
| `not_found` | 404 | Does not exist, or is not the caller's | Drop the local copy |
| `rate_limited` | 429 | Too many requests; `params.retry_after_s` | Wait that long |
| `internal_error` | 500 | Server fault | Show a general failure; report `request_id` |
| `service_unavailable` | 503 | The server is busy | Try again shortly |
| `locale_not_found` | 404 | Language not delivered; `params.locale` | Fall back to English |
| `auth_method_disabled` | 400 | This sign-in method is off | Offer only the methods in `/app/config` |
| `identifier_invalid` | 422 | Not an e-mail address | Ask the user to correct it |
| `otp_cooldown` | 429 | Too soon for another code; `params.retry_after_s` | Show the countdown |
| `otp_locked` | 429 | Too many wrong codes; `params.retry_after_s`, `params.minutes` | Show the wait |
| `otp_daily_limit` | 429 | Ten codes were sent today; `params.retry_after_s` | Tell the user to try tomorrow |
| `otp_incorrect` | 400 | Wrong code; `params.attempts_left` | Let the user type it again |
| `otp_invalid_or_expired` | 400 | Code used, replaced or expired | Offer a new code |
| `delivery_failed` | 502 | The code could not be sent | Ask again at once; the attempt is not counted |
| `account_pending_deletion` | 403 | The account is waiting to be deleted | Offer to keep it: `DELETE /me/deletion` |
| `deletion_not_pending` | 409 | There is no deletion request to withdraw | Reload `/me` |
| `image_invalid` | 422 | Not a readable JPEG or PNG | Ask for another picture |
| `storage_unavailable` | 503 | Picture storage is down | Try again later |
| `bind_proof_invalid` | 403 | The server has never heard from a monitor with this serial | Check the serial and the monitor's setup |
| `device_not_seen` | 409 | The monitor has not reported in the last two hours | Ask the user to switch it on and check Wi-Fi, then retry |
| `device_bound_elsewhere` | 409 | The monitor belongs to another account | It must be unbound there first |
| `device_limit_reached` | 409 | The account already has its monitor; `params.limit` | Unbind the other one first |
| `device_offline` | 409 | A report needs a monitor that reported within two hours | Ask the user to check the monitor |
| `no_readings` | 409 | A report needs at least one reading | Wait for the first reading |
| `diagnosis_quota_exhausted` | 402 | The free reports of the month are used; `params.limit`, `params.used`, `params.resets_at` | Show the subscription prompt |
| `device_not_bound` | 409 | Upload for a monitor nobody owns | Upload endpoints only |
| `device_key_invalid` | 401 | Missing or wrong `X-Device-Key` | Upload endpoints only |

## Testing without hardware

No real monitor can talk to this environment yet. Monitors are virtual: you create and drive them in the [web simulator](https://plantie-game-dev-web-441712149570.asia-southeast1.run.app).

The simulator's Device Lab and Dev Tools need the **tester key**. Ask the backend owner for it and enter it once at the top of the simulator. Never build it into the app: it can read every sign-in code and wipe all data.

### A monitor with data, in four steps

1. In the simulator, open **Device Lab** and press **Create virtual device**.
2. On the simulator's phone, press **Bind Device Now**, pick the device and sign in with the e-mail address you use in your app.
3. In the Device Lab, pick a preset such as **Dry soil** and press **Send now**. **Auto-stream** keeps sending; **Backfill** fills up to 30 days of history.
4. Sign in to your app with the same address. It sees the same monitor, plant and readings.

To test binding from your own app instead, skip step 2 and send the device's **Serial** with `POST /devices`. A virtual monitor can be bound for two hours after it was created or last reported; after that, press **Report in** first.

### What the simulator lets you provoke

| To test | Do this in the simulator |
| --- | --- |
| Each emoji status and gauge level | Device Lab: presets and sliders, then **Send now** |
| The offline state | Device Lab: **Go offline** (moves the server clock 2 h 5 min ahead) |
| The paywall after five reports, and unlocking | Dev Tools: **Membership**, grant or revoke |
| A new month's allowance, or the end of the 7-day deletion window | Dev Tools: **Clock** |
| `device.display` in both power modes | Device Lab: the face block, **Power** |
| A sign-in code without a mailbox | Dev Tools: **Sign-in codes**, or the purple helper on the phone |

The environment is shared. The clock and **Reset** affect everyone, so agree before using them.

### Calling the test tools directly

For automated tests, the same tools are HTTP endpoints under `/dev/v1` on the API host, outside `/api/v1`. Each needs the header `X-Dev-Token: <tester key>`. They exist only in this test environment.

| Endpoint | What it does |
| --- | --- |
| `GET /dev/v1/outbox?to=<address>` | Sign-in codes sent to an address, newest first: `items[0].code` |
| `POST /dev/v1/devices` with `{}` | Creates a virtual monitor; the answer has `items[0].serial` |
| `POST /dev/v1/iot/publish` | A message from the monitor: a start-up notice or readings |
| `POST /dev/v1/entitlements` with `{"identifier":"<e-mail>","days":30}` | Grants membership |
| `GET /dev/v1/state` | Server time and how far the clock was moved |
| `POST /dev/v1/clock/advance` with `{"seconds":3600}` | Moves the clock forward |

Addresses under `example.test` are never e-mailed, so use them for automated sign-ins and read the code from the outbox.

Real addresses share a ceiling of 200 sign-in e-mails a day in this environment. Beyond it, `/auth/code` answers `502 delivery_failed` until the next day.

A reading sent as the monitor would send it. Use the server's time from `/dev/v1/state` for both timestamps, as Unix seconds:

```bash
curl -s -X POST https://plantie-game-dev-server-441712149570.asia-southeast1.run.app/dev/v1/iot/publish \
  -H "X-Dev-Token: $TESTER_KEY" -H 'Content-Type: application/json' -d '{
  "id": "<serial>", "type": "telemetry_batch", "ts": 1795154627, "boot_id": "test",
  "packet_id": "test-1", "packet_seq": 1, "communication_mode": "NORMAL_5M",
  "power_mode": "active", "battery": 90,
  "records": [{"sample_seq": 1, "sampled_at": 1795154627,
    "params": {"temperature": 24.1, "humidity": 60, "soil": {"humidity": 12}}}]
}'
# {"result":"stored","device_id":"<serial>","kind":"telemetry_batch","accepted":1,"duplicates":0,"rejected":0}
```

Add `"sub_device": {"id": "PE-TEST01"}` beside `battery`, and the server also fills `device.display` for that face.

## Not built yet

| Not there yet | What the app sees today |
| --- | --- |
| Subscriptions | Membership can only be granted from the simulator. The paywall trigger (`402 diagnosis_quota_exhausted`) and `membership.is_vip` already work. |
| Push notifications and the message centre | Nothing is pushed. `PUT /installations/{id}` already accepts `push_token`, `push_environment` and `push_authorization`. |
| Shop, orders, coupons, spending points, invitations | No endpoints. `GET /points` shows the balance and its history only. |
| Real monitors | Only virtual monitors work. Bluetooth set-up of a real monitor cannot be tested against this environment. |
| Firmware updates | `firmware_update_available` is always `false`. |
| Signal strength | The monitor does not report it: `signal` is always `unknown`. |
| Reporting interval | `report_interval_min` is stored, but the monitor keeps its own rhythm. `reported_interval_min` says what it really does. |
| Light | `light_lux` is recorded when the monitor sends it, but it is not judged: reports say "not measured". |
| Phone sign-in | Off: `auth.phone` is `false` in `/app/config`. |
| Legal links | `legal.terms_url`, `legal.privacy_url` and `legal.support_url` are empty in this environment. |

The contract is built so that changes within `/api/v1` are additive: new endpoints, new optional fields, new values in open sets, new error codes. A client that ignores unknown fields and treats unknown values as "other" keeps working.

Something unclear or missing? Tell the backend owner which section.
