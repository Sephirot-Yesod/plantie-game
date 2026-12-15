# plantie-game — plantemoji backend and simulator

Backend for the plantemoji plant monitor's iOS companion app (PRD v1.0, 2026-11-19), written
in Go, with a web simulator for testing without hardware or an iPhone.

This first pass covers the **core loop**: accounts, device binding, readings and history,
the emoji status, diagnosis with the monthly free allowance, translations from the backend.
Shop, subscriptions, push and the admin console come in later milestones.

| Read this | For |
|---|---|
| [`doc/API.md`](doc/API.md) | Calling the API (iOS team): conventions, flows, error codes |
| [`doc/api-guide/`](doc/api-guide/plantemoji-api-guide.md) | The guide handed to app developers: the hosted test API from the first call to every endpoint, with example answers. Markdown, and a [PDF](doc/api-guide/plantemoji-api-guide.pdf) with the binding diagram |
| [`server/api/openapi.yaml`](server/api/openapi.yaml) | The contract (generate the Swift client from it) |
| [`doc/PROTOCOL.device.md`](doc/PROTOCOL.device.md) | How the monitor talks to the backend (the hardware and protocol of the plantie system) |
| [`doc/DEPLOY.gcp.md`](doc/DEPLOY.gcp.md) | The hosted test environment on Google Cloud: links, the tester key, releasing, cost |
| [`doc/ARCHITECTURE.md`](doc/ARCHITECTURE.md) | How the server is built and why |

## Quick start

Needs Go (1.21 or newer fetches the 1.27 toolchain named in `server/go.mod` by itself),
Docker, `psql`, and Node 20.9 or newer for the simulator.

```bash
cp .env.example .env     # local settings; works as-is with the compose file
make up                  # Postgres :5464, Mailpit :8425, MinIO :9400
make migrate seed        # schema, translations, plant types
make run                 # API with developer tools on http://localhost:8400

make web-install         # once
make web                 # simulator on http://localhost:3400
```

Then open http://localhost:3400: create a virtual device in the Device Lab, bind it in the
phone frame (the sign-in code is shown under Dev Tools, and in Mailpit at
http://localhost:8425), move the sliders, send readings, generate a diagnosis. The Guide
panel lists the four acceptance walks, and one for the monitor's face, step by step;
[`doc/walkthrough/core-loop.gif`](doc/walkthrough/core-loop.gif) shows them being walked, and
[`doc/walkthrough/monitor-face.gif`](doc/walkthrough/monitor-face.gif) the monitor's face
in the Device Lab: acknowledged, failing to write, on battery, swapped and removed.

The API server and the simulator listen on this computer only (`127.0.0.1`), because the
local server runs with developer tools that can read sign-in codes and move the clock.

The ports are chosen so this stack runs next to plantie's own (5432, 8000, 9000, 3003 …).

## Everyday commands

| Command | What it does |
|---|---|
| `make run` | Server with developer tools (`-tags devtools`) |
| `make test` | Unit tests only (no database) |
| `make test-int` | All tests against the local Postgres (a fresh database per test) |
| `make e2e` | The PRD's acceptance journeys against a freshly built server and database |
| `make qa` | The full gate: format, generated code, build, vet, staticcheck, race tests, govulncheck |
| `make gen` | Regenerate Go and TypeScript from `openapi.yaml` and `queries/*.sql` |
| `make db-reset` | Drop, recreate, migrate and seed the local database |
| `make sweep NAME=purge_plants` | Run one background sweep now |
| `make i18n-export` | Re-extract the UI strings from the saved prototype page |
| `make species-import` | Rebuild the plant types from the plantie repository (`PLANTIE=../plantie`) |
| `make web-check` | Type-check and build the simulator |

## Changing things

- **An endpoint:** edit `server/api/openapi.yaml`, run `make gen`, implement the generated
  method in the domain's `handler.go`. The compiler lists what is missing. Requests are
  validated against the contract automatically, and tests validate every response.
- **A query:** add it to `server/queries/*.sql`, run `make gen`. Pass time as `@now`; SQL
  never reads the database clock (a test checks).
- **The schema:** add `server/migrations/NNNNN_name.sql` (goose format, zero-padded). The
  server refuses to start until `make migrate` has run.
- **Text:** UI strings from the prototype are in `server/seed/i18n/<locale>.json`
  (generated). Hand-written strings go in `app.json` (client) or `srv.json` (server), one
  key with all five languages. `make seed` loads them; tests require every language.
- **A table with a `user_id` column:** register how it is erased in
  `server/internal/server/purge.go`, or the purge-coverage test fails.
- **Plant types:** `server/seed/species.json` is generated from plantie's catalogue. Change
  the importer (`server/cmd/speciesimport`) or the data in plantie, run
  `make species-import`, then `make seed`. Translated names go in `srv.json` as
  `srv.species.<key>`.

## The monitor

The hardware is the one the plantie system uses: it reports through AWS IoT (the server
reads the queue an IoT rule fills, `AWS_IOT_*` settings in `.env.example`) and is bound by
its id. Locally nothing of AWS is needed: the Device Lab sends the same messages through a
developer endpoint that stands in for AWS IoT and the queue. The server also drives the
monitor's **face** (its small screen): a display message with an acknowledgement while the
monitor is plugged in, a shadow document while it runs on battery. Locally that goes to a
stand-in as well (`IOT_LINK=simulated`), and the Device Lab plays the monitor. Everything
that reaches a real monitor is off unless configured. See `doc/PROTOCOL.device.md`,
including what is not built yet (the monitor's local rules, the low-power rhythm, firmware
updates).

Give this backend its own topic prefix, queues and IoT rules. Pointed at an environment that
another backend serves (plantie's `plantie-dev` or `plantie-prod`), it would take part of
that backend's readings and write to its monitors' screens.

## Developer tools

`make run` builds with `-tags devtools`; with `DEV_TOOLS_ENABLED=true` (the `.env.example`
default) the server exposes `/dev/v1/*`: read sign-in codes, create virtual monitors, move
the clock forward, grant membership, run sweeps. A release build (`infra/Dockerfile.server`)
does not contain this code, and the configuration refuses to start in production with it
enabled. See `doc/API.md`, section 7.

## Deployment (later milestone)

`infra/Dockerfile.server` builds a static image. Roll-out order: `server migrate up` as a
job, `server seed`, then the new `server serve` instances. The server refuses to start
against a database that still needs migrating.
