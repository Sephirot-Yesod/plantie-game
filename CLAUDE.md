# CLAUDE.md

Guidance for Claude Code when working in this repository.

## What this is

Go backend (`server/`) for the plantemoji plant monitor's iOS app, plus a Next.js web
simulator (`web/`) used to test it without hardware. The PRD is
`~/Documents/Codex/2026-11-19/can/outputs/plantemoji-requirements-en.md`; the interactive
prototype it refers to is saved at `doc/prototype/plantemoji-prototype.html`. The sibling
repos `../plantie` (the existing Python system) and `../plantie-go` (the team's Go
conventions) are references, not dependencies. Two things are taken from plantie on the
owner's decision: the hardware (same device protocol through AWS IoT in both directions,
bound by id; see `doc/PROTOCOL.device.md`, `server/internal/iotingest` for what the monitor
sends and `server/internal/display` for the face the server drives) and the plant types
(`server/seed/species.json`, regenerated with `make species-import`).

Read `doc/ARCHITECTURE.md` before structural changes and `doc/API.md` before API changes.

## Commands

Run from the repository root.

```bash
make up            # Postgres :5464, Mailpit :8425, MinIO :9400 (docker compose)
make migrate seed  # schema + translations + plant types
make run           # API with developer tools on :8400
make web           # simulator on :3400 (make web-install once)
make gen           # regenerate internal/apigen, internal/db, web types
make species-import  # rebuild seed/species.json from ../plantie (then make seed)
make test-int      # all Go tests against the local Postgres
make e2e           # acceptance journeys against a freshly built binary and database
make qa            # the full gate; run it before saying work is done
```

A hosted test environment runs on Google Cloud (`doc/DEPLOY.gcp.md`). Release it with
`STAGE=release infra/gcp/deploy.sh infra/gcp/plantie-game-dev.env`. The script names its
project on every call: the machine's default `gcloud` project belongs to another product
and must never be used or changed. A release never applies organisation policies or takes
access controls away, and an agent does neither on its own initiative: `STAGE=public` and
the like are run only when the owner asks for exactly that. That
environment sends real e-mail through the plantie system's Brevo account: use addresses
under `example.test` for anything automated (they are never mailed).

One test: `cd server && TEST_DATABASE_URL='postgres://plantie:plantie@localhost:5464/postgres?sslmode=disable' go test -tags devtools -run TestName ./internal/server/`.
Without `TEST_DATABASE_URL`, database tests skip.

## Rules of this codebase

- **Spec first.** `server/api/openapi.yaml` is the source of truth. Change it, `make gen`,
  then implement. Never hand-edit `internal/apigen` or `internal/db`. Keep the contract
  client-friendly: no `allOf/oneOf/anyOf`, no `nullable` (absent means no value), named
  schemas only, `enum` only for client-chosen input, one 2xx per operation plus the shared
  `default` error. Every string a client can send needs an `enum`, a `format`, or a
  `pattern` with `maxLength` (free text: `'^[^\x00-\x1F\x7F]*$'`, so no control characters
  reach PostgreSQL). `internal/apigen/contract_test.go` enforces all of this.
- **Time comes from `clock.Clock`**, passed into SQL as `@now::timestamptz`. No `now()` in
  queries or migrations; columns are `timestamptz(0)`. This is what lets tests and the
  developer tools move time.
- **Errors are `*httpx.APIError`** with a stable lower_snake code. A new code needs a text
  in all five languages in `server/seed/i18n/srv.json` (`srv.error.<code>`), or a test fails.
  Never put `err.Error()` in a response; use `httpx.Internal(err)`.
- **Layering:** handler (wire types only) → service (rules) → `db.Queries` / hand-written
  SQL in a `store.go`. Handlers do not query.
- **Ownership in SQL:** queries take the user id; what is not the caller's is `404`.
- **Things that must hold together go in one transaction** (`pg.DB.InTx`). Lock the user
  row before the device row.
- **New table with `user_id`:** add it to a purger in `internal/server/purge.go`.
- **Developer endpoints** live in `internal/devtools` behind the `devtools` build tag and
  are never part of the OpenAPI contract. What they remember goes in the `settings` table
  (`shared.go`), never in the memory of the process: a hosted server can run as several.
- **Nothing reaches a real monitor by accident.** What the server sends goes through
  `display.Link`. Tests use `testkit.App.Cloud`, local runs `IOT_LINK=simulated`; never run
  the server or a test with real AWS credentials or against plantie's topic prefixes. A
  network call is never made inside a database transaction: claim a row, call, record.
- **The device formats are plantie's.** Do not rename or drop a field of a display message,
  an acknowledgement or a shadow document: the same firmware reads them.
- **Translations:** `<locale>.json` files are generated from the prototype (`make
  i18n-export`); hand-written keys go in `app.json` / `srv.json` with all five languages
  and identical `{placeholders}`.
- Comments explain why, in English. Match the surrounding style; `gofmt` is enforced.

## Simulator (`web/`)

Next.js 16, React 19, Tailwind 4. Read `web/AGENTS.md` before writing Next.js code: this
version differs from older ones. The simulator stands in for the iOS app and for hardware;
it is a test tool, not a product.

- Nothing is mocked in the browser. Every phone screen calls `/api/v1` through
  `src/lib/api/client.ts` (typed by the generated `src/lib/api/schema.d.ts`); the Device Lab
  and Dev Tools call `/dev/v1` through `src/lib/api/dev.ts`.
- All phone text comes from the language bundle (`t("key")`). New keys go in
  `server/seed/i18n/app.json` in all five languages; `npm run check` fails on a key the
  bundles do not have.
- Limits and windows come from `GET /app/config`, not from constants.
- `make web-check` = type check + i18n key check + build. To check a change in a real
  browser without the Chrome extension, drive a headless Chrome over the DevTools protocol
  (`--headless=new --remote-debugging-port=… --user-data-dir=<throwaway>`).

## Testing conventions

- API tests live in `server/internal/server/*_test.go` and use `internal/testkit`: the whole
  server over HTTP, a fake clock (`app.Clock.Advance`), a fresh database per test, every
  response validated against the contract. Use `testkit.Parallel` + `Client.Try` for races.
- Decode each response into a fresh struct: absent fields do not overwrite earlier values.
- `make e2e` is black-box: HTTP and `/dev/v1` only.

## Scope

The first pass is the core loop. Shop, coupons, points spending, subscriptions (StoreKit),
push and the admin console are later milestones (see `doc/ARCHITECTURE.md` section 9); do
not start them without being asked. PRD issues and the defaults chosen for them are listed
in the approved plan and summarised in `doc/ARCHITECTURE.md`.
