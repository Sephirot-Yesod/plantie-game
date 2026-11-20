# plantemoji API guide

For the iOS team and anyone calling the backend. The contract itself is
[`server/api/openapi.yaml`](../server/api/openapi.yaml): 34 operations, every request and
response shape, generated into the Go server and checked on every request and in every test.
This guide covers what a schema cannot say: conventions, the order of calls, and what each
error means.

- Local server: `http://localhost:8400` (`make run`). The contract is also served at
  `GET /api/v1/openapi.json` outside production.
- The web simulator in `web/` uses exactly these endpoints and is a working reference client.
- Hardware and firmware: see [`PROTOCOL.device.md`](PROTOCOL.device.md).

## 1. Generating the Swift client

Use [swift-openapi-generator](https://github.com/apple/swift-openapi-generator) on
`server/api/openapi.yaml`. The document is written with that generator in mind:

| Rule in the contract | Why |
|---|---|
| Timestamps are UTC with whole seconds (`2026-11-19T08:00:00Z`) | The generator's default date decoder rejects fractional seconds. |
| Values that may gain members are plain strings ("open set" in the description) | A closed `enum` fails to decode when the server adds a value. Treat unknown values as "other". |
| Arrays are always present, never `null` | Optional arrays decode awkwardly. |
| A field with no value is **absent**; the API never sends `null` | One rule for optionals. When you re-fetch an object, replace your copy; do not merge. (In requests, only the two upload schemas `ReadingInput` and `DeviceReport` accept `null`, because firmware often writes it for "not measured".) |
| No `allOf` / `oneOf` / `anyOf`; every object is a named schema | Readable generated types. |
| One success status per operation, plus the shared `default` error | Adding a status later would be source-breaking. |

`enum` is used only for values the client chooses (`channel`, `platform`,
`temperature_unit`, `range`, `report_interval_min`).

## 2. Conventions

| Topic | Rule |
|---|---|
| Base path | `/api/v1` |
| Format | JSON, `snake_case`. Ids are UUID strings. |
| Units | Temperature in °C, humidity and soil moisture in %, always. `temperature_unit` is a display preference; convert in the app. Text the server writes (reports) already uses the account's unit. |
| Authentication | `Authorization: Bearer <access_token>`. See section 3. |
| Install id | Send `X-Installation-Id: <uuid>` on every request (section 4.1). |
| Ownership | Anything that is not yours answers `404 not_found`, the same as something that does not exist. |
| Language | `?lang=` wins, then `Accept-Language`, then the account's language, then English. Set `Accept-Language` to the **in-app** language on every request; iOS otherwise sends the system languages. Regional tags are fine (`de-AT` gives German). |
| Lists | `?limit=` (default 20, max 100) and `?cursor=`. The answer is `{"items": [...], "next_cursor": "..."}`; no `next_cursor` means the end. Cursors are opaque. |
| Retries | `GET`, `PUT`, `PATCH`, `DELETE` are safe to repeat. Uploading the same reading twice is harmless. `POST /diagnoses` needs an `Idempotency-Key` (section 4.6). |
| Request ids | Every response has `X-Request-Id`; errors repeat it as `request_id`. Quote it in bug reports. |
| Text | Text you send is one line: control characters (line breaks, tabs, NUL) are refused with `422 invalid_request`. Lengths are counted in Unicode code points (in Swift `text.unicodeScalars.count`, not `text.count`). Trim before sending. |
| Body size | 1 MB, except avatar uploads (5 MB): `413 payload_too_large` with `params.max_bytes`. Sign-in is checked first, so an upload with an expired token answers `401 token_expired` (refresh, then repeat). |

### Errors

Every failure, from any layer, has this shape:

```json
{
  "code": "device_bound_elsewhere",
  "detail": "This device is bound to another account. It must be unbound there first.",
  "params": { "limit": 1 },
  "request_id": "0193e7a4-5b1c-7d2e-9f3a-1c2d3e4f5a6b"
}
```

- Branch on **`code`**. Codes are stable and never renamed; new ones may appear, so handle
  unknown codes as a generic failure.
- `detail` is already in the request's language and can be shown to the user.
- `params` carries the values that belong to the code (table in section 6).
- `422 invalid_request` lists what is wrong: `params.fields = [{"in": "body", "field":
  "readings.3.measured_at", "message": "…"}]`.
- `429` responses carry `params.retry_after_s` and a `Retry-After` header.

## 3. Sessions

Sign-in is passwordless: a six-digit code by e-mail (SMS exists but is switched off until a
provider is chosen; `GET /app/config` says which methods are live).

```
POST /auth/code    {channel: "email", identifier: "a@b.co"}   -> {challenge_id, resend_after_s: 60, expires_in_s: 600}
POST /auth/verify  {challenge_id, code}                       -> {tokens, user, is_new_user}
```

- The first successful verification creates the account (`is_new_user: true`). The answer
  to `/auth/code` is the same whether or not an account exists.
- PRD FR-1 rules, enforced by the server: a new code after 60 s (`otp_cooldown` before
  that), five wrong codes lock the address for 15 minutes (`otp_locked`), at most ten codes
  a day (`otp_daily_limit`). A resend invalidates the previous code.
- A new account takes its language and time zone from the install (section 4.1).

**Tokens.** `access_token` lasts 30 minutes. `refresh_token` goes in the Keychain and
changes on every refresh:

```
POST /auth/refresh {refresh_token} -> {access_token, refresh_token, expires_in_s}
```

| Situation | What to do |
|---|---|
| `401 token_expired` | Refresh once, repeat the call. Make the refresh single-flight: several calls failing at once must share one refresh. |
| Refresh answered, app crashed before storing it | Retry with the old refresh token within 60 s: the server returns the same new token. |
| `401 session_revoked` or `refresh_token_invalid` | The session is over (signed out, replayed token, account deleted). Drop the tokens and show sign-in. |
| `401 unauthorized` | No token, or one the server cannot read (for example after its signing key was changed). If a token was sent: refresh once and repeat the call; if the answer is `unauthorized` again, drop the tokens and show sign-in. |

`POST /auth/logout` ends the session and detaches the install, so nothing more is pushed to
this phone for the account. Membership, role and language are never read from the token;
they apply the moment they change.

## 4. Flows

### 4.1 App launch

1. `GET /app/config` — minimum app version, legal links, languages, sign-in methods, and
   `limits`: the numbers the app shows or enforces (free diagnoses per month, device name
   length, reporting intervals, offline threshold, batch size, avatar size, days of data
   kept after unbinding, days a deletion can be withdrawn). Read them from here instead of
   hard-coding them; they are configuration.
2. `GET /i18n/bundles/{locale}` with `If-None-Match: <stored ETag>` — `304` when unchanged,
   otherwise all UI strings merged over English (a missing translation carries the English
   text, so no key is ever missing). Keep the bundle on disk; placeholders are `{name}`.
3. `PUT /installations/{installation_id}` — once per launch, signed in or not, with
   `platform`, `app_version`, `locale`, `timezone` and, from the push milestone on, the APNs
   token. `installation_id` is a UUID the app creates on first launch and keeps in the
   Keychain. With a valid token the install is linked to the account. The call never fails
   because of the account (an expired token is simply ignored), so do not use it to find
   out whether a token still works.
4. Signed in: `GET /home`.

### 4.2 Onboarding and binding (PRD FR-1)

The monitor is the hardware of the plantie system: it has Wi-Fi, sends its readings to the
cloud by itself, and is bound by its id (details in [`PROTOCOL.device.md`](PROTOCOL.device.md)).

```
set the monitor up over Bluetooth (Wi-Fi) and read its device id
wait until it is connected
POST /auth/code, POST /auth/verify           (if not signed in)
POST /devices {serial}                       -> {device, plant, already_bound, points_awarded, points_balance}
```

- `serial` is the device id, for example `Plantiemoji-000042`.
- `403 bind_proof_invalid`: the server has never heard from a monitor with this id.
- `409 device_not_seen`: the monitor has not reported to the cloud in the last two hours.
  It is switched off or not on Wi-Fi yet; let the user check, then try again.
- `409 device_bound_elsewhere`: it belongs to another account and must be unbound there.
- `409 device_limit_reached`: this release allows one device per account (`params.limit`).
- `429 rate_limited`: too many attempts (20 an hour per account, 10 an hour per device id).
- Binding the device you already have returns `already_bound: true` and no points.
- `points_awarded` is 100 on an account's first bind with a monitor that has never earned
  the bonus, otherwise 0. Show it on the success screen.
- A plant ("My plant", generic type) is created with the binding; `PATCH /plants/{id}` sets
  name, location, plant type and the watering reminder time.
- `claim_code` in the request is for hardware with a pairing secret and is ignored otherwise.

The binding lives on the server. Local state is a cache: `GET /home` → `binding_state`
decides between onboarding (`unbound`) and the monitoring home (`bound`).

**Choosing the plant type.** There are about 1,100 types (species and whole genera, from
the plantie catalogue), so the picker is a search box:

- `GET /species?q=monst` returns a page of matches (default 30, `limit` up to 100,
  `next_cursor` for more). The text is looked for in the Latin name, the English common
  name and, where a translation exists, the name in the request's language. Without `q` the
  list starts with the generic type and continues by Latin name.
- `GET /species/{species_key}` returns one type, for showing the current choice.
- `name` is what to show (translated name, else English common name, else Latin name);
  `rank` is `species`, `genus` (less precise numbers) or `generic`.

### 4.3 Readings (PRD FR-2)

**The app does not upload readings.** The monitor sends them itself (every five minutes, or
hourly in its low-power mode), and the app reads `GET /home` and the history endpoints.
After binding, the first values usually appear within five minutes; the samples the
monitor took in the ten minutes before it was bound are kept, so there is often a value at
once.

For hardware without its own connection the API has two upload endpoints, which the current
monitor does not use:

```
POST /devices/{device_id}/readings          (the owner's app uploads for the device)
POST /ingest/devices/{serial}/readings      (the device uploads with X-Device-Key)
{ "readings": [ {"measured_at": "2026-11-19T08:00:00Z", "temperature_c": 24.1, "humidity_pct": 45, "soil_moisture_pct": 38} ],
  "device":   { "battery_pct": 86, "rssi_dbm": -58, "firmware_version": "2.1.4", "report_interval_min": 10 } }
-> { "accepted": 1, "duplicates": 0, "rejected": [], "desired": {"report_interval_min": 10}, "server_time": "…" }
```

- Up to 500 readings per call. Each reading is judged separately; `rejected` lists
  `{index, reason}`: `in_future` (more than 5 minutes ahead of the server), `too_old` (more
  than 30 days), `before_binding`, `empty`, `out_of_range`, `duplicate_in_batch`.
- `duplicates` are readings the server already had. Retrying a whole batch is safe.

### 4.4 Home (PRD FR-2)

`GET /home` returns everything for the Monitor tab in one call: `binding_state`, `device`
(name, battery, signal, `online`), `plant`, `latest_reading`, `mood`, `metrics` (three
gauges: value, `level`, localized `label`, `range`), `diagnosis_quota`, `latest_diagnosis`,
`membership`, `points_balance`, `refresh_after_s`.

- Poll again after `refresh_after_s` while in the foreground and on pull-to-refresh.
- `device.online` is false when no new reading arrived for two hours. `mood.state` is then
  `offline`; keep showing the last values with an offline indicator. `device.signal` is
  `unknown` with the current hardware, which does not report signal strength.
- A gauge's `range` is what the reading was judged by. For air humidity it depends on the
  temperature of the reading (the plant data describes dryness as vapour pressure deficit),
  so the same plant shows a different ideal humidity range in a cool room than in a hot one.
  Show the range that comes with the reading; do not cache it per plant type.
- `mood.code` is the status (`happy`, `thirsty`, `drowned`, `hot`, `cold`, `frozen`, `dry`,
  `stuffy`, `doze_off`, `hibernation`, `peaceful`); `mood.emoji` is a fallback when the app
  has no artwork for a code.
- Cache the last answer for cold starts and offline use (PRD section 7).

### 4.5 History (PRD FR-3)

- `GET /plants/{id}/history?range=24h|7d|30d[&tz=Europe/Berlin]` — chart buckets (10
  minutes, hours, calendar days in the given or the account's time zone) with average,
  minimum and maximum per metric, plus `stats` for the whole range. Buckets without data are
  left out.
- `GET /plants/{id}/readings` — the list of recent readings, newest first.
  `?after=<measured_at of your newest>` returns only what is new.

### 4.6 Diagnosis (PRD FR-4)

```
POST /diagnoses {plant_id}        header: Idempotency-Key: <uuid per tap>
```

- Create one `Idempotency-Key` per user action and reuse it for retries of that action. A
  retry returns the same report and does not use the allowance twice.
- `402 diagnosis_quota_exhausted` (`params.limit`, `params.resets_at`): show the
  subscription prompt. `409 device_offline`: the device has not reported for two hours.
- Free accounts get five per calendar month in the account's time zone
  (`GET /diagnosis-quota`, also in `/home` and `/me`). Members are unlimited and their
  diagnoses are not counted.
- The report: `score`, `verdict`, `dimensions` (temperature, air humidity, soil moisture,
  light — light reads "not measured" on the first hardware), `tips`, a seven-day
  `care_plan`, and `expert`. `expert.locked` is true for non-members; the content is stored
  with every report, so earlier reports unlock when the user subscribes.
- `GET /diagnoses` and `GET /diagnoses/{id}` never use the allowance and answer in the
  request's language, also for reports made in another language.

### 4.7 Device management and unbinding (PRD FR-5)

- `GET /devices/{id}`, `PATCH /devices/{id}` with `name` (1 to 20 characters, counted as
  Unicode code points; trim before sending) and/or `report_interval_min` (10, 30, 60).
  The interval is stored, but the current hardware decides its own rhythm (every five
  minutes, or hourly in low-power mode); `reported_interval_min` says what it is doing.
  Making the setting take effect needs the device-rules channel that is not built yet
  (`PROTOCOL.device.md`, section 8).
- **The face.** The monitor carries a small detachable screen. `display` of a device says
  what it should show now: `face_id`, `epoch`, `revision`, `code` (the same as `mood.code`),
  `emoji`, `ble_command` and `power_mode`. A monitor that is plugged in (`active`) is sent
  this by the server. A monitor on `battery` sleeps: when the app is near it, it can write
  `ble_command` to the face over Bluetooth itself, **once per `epoch` and `revision`**.
  `display` is absent when the monitor reports no face or has not sent a usable reading since
  it was bound (`PROTOCOL.device.md`, section 7).
- `DELETE /devices/{id}` unbinds. From that moment the plant's readings and reports are not
  readable and nothing is sent about it; clear the local copy and show onboarding. The
  server keeps the data for 30 days: binding the same monitor to the same account again
  within that time brings plant, history and settings back. Another account never sees it.

### 4.8 Profile and account deletion (PRD FR-12)

- `GET /me` → `user`, `membership`, `points_balance`, `diagnosis_quota`.
  `PATCH /me` changes `nickname` (empty clears it), `language`, `temperature_unit`,
  `timezone`. Update `timezone` when the phone's zone changes.
- `PUT /me/avatar` with `Content-Type: image/jpeg` or `image/png` and the image bytes as the
  body; `DELETE /me/avatar`.
- `GET /points` — balance and history.
- `POST /me/deletion` starts deletion. Immediately: devices are unbound, **all sessions end
  (this one too)**. After `purge_after` (seven days) the account and its data are erased.
  Until then the owner can sign in again: the session works only for `GET /me` (which shows
  `status: "pending_deletion"` and `deletion.purge_after`), `DELETE /me/deletion` (withdraw),
  `POST /auth/logout` and the launch-time `PUT /installations/{id}`; everything else answers
  `403 account_pending_deletion`. The length of the window is
  `limits.account_deletion_grace_days` in `GET /app/config`.

## 5. Operations

| Method and path | Auth | Purpose |
|---|---|---|
| `GET /app/config` | – | Configuration before sign-in |
| `GET /i18n/locales` | – | Languages with their bundle version |
| `GET /i18n/bundles/{locale}` | – | UI strings (ETag / 304) |
| `PUT /installations/{installation_id}` | optional | Register or update the install |
| `POST /auth/code` | – | Send a sign-in code |
| `POST /auth/verify` | – | Code → session |
| `POST /auth/refresh` | refresh token | New access token, rotated refresh token |
| `POST /auth/logout` | bearer | End the session |
| `GET /me`, `PATCH /me` | bearer | Account, membership, points, allowance |
| `PUT /me/avatar`, `DELETE /me/avatar` | bearer | Profile picture |
| `POST /me/deletion`, `DELETE /me/deletion` | bearer | Request / withdraw account deletion |
| `GET /points` | bearer | Points balance and history |
| `GET /home` | bearer | The Monitor tab |
| `GET /devices`, `POST /devices` | bearer | List; bind |
| `GET /devices/{id}`, `PATCH`, `DELETE` | bearer | Details; rename / interval; unbind |
| `POST /devices/{id}/readings` | bearer | Upload readings (app as gateway) |
| `POST /ingest/devices/{serial}/readings` | `X-Device-Key` | Upload readings (device itself) |
| `GET /plants`, `GET /plants/{id}`, `PATCH /plants/{id}` | bearer | Plant profile |
| `GET /plants/{id}/history` | bearer | Chart data for 24h / 7d / 30d |
| `GET /plants/{id}/readings` | bearer | Recent readings |
| `GET /species`, `GET /species/{species_key}` | bearer | Search plant types; one plant type |
| `GET /diagnosis-quota` | bearer | Free allowance |
| `POST /diagnoses`, `GET /diagnoses`, `GET /diagnoses/{id}` | bearer | Diagnose; history; one report |

Outside the contract: `GET /healthz`, `GET /readyz` (both also say which build is running),
and the developer endpoints (section 7). On the hosted test environment only `/readyz` can
be reached: Google's front end keeps `/healthz` to itself.

## 6. Error codes

| Code | Status | Meaning | `params` |
|---|---|---|---|
| `invalid_request` | 422 | A parameter or body field is wrong | `fields` |
| `malformed_request` | 400 | The body is not readable JSON | |
| `unsupported_media_type` | 415 | Wrong `Content-Type` | |
| `payload_too_large` | 413 | Body over the size limit | `max_bytes` |
| `unauthorized` | 401 | No credentials, or a token the server cannot read (see section 3) | |
| `token_expired` | 401 | Access token expired: refresh | |
| `session_revoked` | 401 | Session ended: sign in again | |
| `refresh_token_invalid` | 401 | Refresh token unknown or expired | |
| `forbidden` | 403 | Not allowed | |
| `not_found` | 404 | Does not exist, or is not yours | |
| `method_not_allowed` | 405 | Wrong HTTP method for the path | |
| `rate_limited` | 429 | Too many requests | `retry_after_s` |
| `internal_error` | 500 | Server fault; quote `request_id` | |
| `service_unavailable` | 503 | Try again shortly | |
| `request_cancelled` | 499 | The client closed the connection before the answer; appears in server logs only | |
| `locale_not_found` | 404 | Language not delivered | `locale` |
| `auth_method_disabled` | 400 | Sign-in channel is off, or the phone's country is not served | |
| `identifier_invalid` | 422 | Not an e-mail address / international phone number | |
| `otp_cooldown` | 429 | Wait before asking for another code | `retry_after_s` |
| `otp_locked` | 429 | Too many wrong codes | `retry_after_s`, `minutes` |
| `otp_daily_limit` | 429 | Daily code limit reached | `retry_after_s` |
| `otp_incorrect` | 400 | Wrong code | `attempts_left` |
| `otp_invalid_or_expired` | 400 | Code used, replaced or expired: request a new one | |
| `delivery_failed` | 502 | The code could not be sent; ask again at once | |
| `account_pending_deletion` | 403 | Account is scheduled for deletion | |
| `deletion_not_pending` | 409 | Nothing to withdraw | |
| `image_invalid` | 422 | Not a readable JPEG or PNG | |
| `storage_unavailable` | 503 | Picture storage is down or not configured | |
| `bind_proof_invalid` | 403 | No monitor with this id is known (or, for hardware with a pairing secret, the claim code is wrong) | |
| `device_bound_elsewhere` | 409 | Device belongs to another account | |
| `device_limit_reached` | 409 | Account already has its device(s) | `limit` |
| `device_not_bound` | 409 | Direct upload for a device nobody owns | |
| `device_not_seen` | 409 | The monitor has not reported to the cloud in the last two hours, so it cannot be bound | |
| `device_key_invalid` | 401 | Missing or wrong `X-Device-Key` | |
| `device_offline` | 409 | Diagnosis needs a device that reported within two hours | |
| `no_readings` | 409 | Diagnosis without any reading | |
| `diagnosis_quota_exhausted` | 402 | Free diagnoses used up | `limit`, `used`, `resets_at` |

Every code has a text in all five languages (`server/seed/i18n/srv.json`, keys
`srv.error.<code>`); a test fails when one is missing.

## 7. Developer endpoints (never for the app)

Compiled only into binaries built with `-tags devtools` (`make run` does that), enabled by
`DEV_TOOLS_ENABLED=true`, refused in production, and guarded by `X-Dev-Token`. The
simulator and `make e2e` use them to test without hardware, an iPhone or waiting.

| Endpoint | Use |
|---|---|
| `GET /dev/v1/state` | Server (business) time, clock offset, limits, sweep names |
| `POST /dev/v1/clock/advance {seconds}` | Move the clock forward (never back) |
| `GET /dev/v1/outbox?to=<address>` | The codes that were "sent", newest first |
| `POST /dev/v1/devices {count?, model?}` | Create virtual monitors; returns `serial`, `claim_code`, `ingest_key` (shown only here) |
| `GET /dev/v1/devices` | Registry with who has what |
| `POST /dev/v1/devices/{serial}/backdate-binding {days}` | Let readings from before the bind be uploaded (for backfilling history) |
| `POST /dev/v1/iot/publish` | What a monitor publishes (`PROTOCOL.device.md`, section 2); stands in for AWS IoT, its rule and the queue |
| `POST /dev/v1/iot/queue` | A complete queue message body, to try out what the queue worker does with it |
| `GET /dev/v1/iot/monitors/{serial}?after=<seq>` | The monitor's side with `IOT_LINK=simulated`: display messages published to it, its display shadow, the state of the server's delivery |
| `POST /dev/v1/iot/display-ack` | What a monitor publishes to acknowledge a display message; stands in for the second IoT rule and its queue |
| `POST /dev/v1/iot/monitors/{serial}/shadow {reported}` | The monitor writing to its display shadow |
| `POST /dev/v1/entitlements {user_id \| identifier, days}`, `DELETE /dev/v1/entitlements?user_id=` | Grant / remove membership (stands in for a purchase) |
| `POST /dev/v1/sweeps/{name}/run` | Run `ensure_partitions`, `cleanup_auth`, `purge_plants` or `purge_accounts` now |
| `PUT` / `DELETE /dev/v1/i18n/{locale}/{key}` | Edit or remove one translation (to see the English fallback) |
| `GET /dev/v1/users?identifier=` | Look up an account |
| `POST /dev/v1/reset` | Empty all user data and reset the clock (local and test only) |

## 8. Not in this release

Shop, orders, coupons, points redemption, invitations, Apple subscriptions
(`POST /subscription/apple/transactions`, App Store Server Notifications), push
notifications and the message centre, and the admin console are later milestones; see the
plan and [`ARCHITECTURE.md`](ARCHITECTURE.md). The data model already has their anchors
(`installations`, `entitlements`, the points ledger, `events`), so they will be added
without changing what exists. Membership today can only come from a developer grant.

Of what the server sends **to** the monitor, the face on its screen is built
([`PROTOCOL.device.md`](PROTOCOL.device.md), section 7). Its local rules and reporting
rhythm and firmware updates are not (section 8).
