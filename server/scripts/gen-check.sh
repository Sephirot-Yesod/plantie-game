#!/usr/bin/env bash
# Fails when the committed generated code differs from what the generators produce now.
# Works without git: the generators write into a scratch copy that is compared with the tree.
set -euo pipefail
cd "$(dirname "$0")/.."

OAPI_CODEGEN="go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.8.2"
SQLC="go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1"

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

mkdir -p "$scratch/before"
cp -R internal/apigen "$scratch/before/apigen"
cp -R internal/db "$scratch/before/db"

$OAPI_CODEGEN -config api/oapi-codegen.yaml api/openapi.yaml
$SQLC generate

status=0
if ! diff -r -q "$scratch/before/apigen" internal/apigen >/dev/null; then
  echo "internal/apigen is out of date with api/openapi.yaml (run 'make gen')"; status=1
fi
if ! diff -r -q "$scratch/before/db" internal/db >/dev/null; then
  echo "internal/db is out of date with queries/ or migrations/ (run 'make gen')"; status=1
fi

if [[ $status -ne 0 ]]; then
  # Leave the tree as it was so the failure is reproducible.
  rm -rf internal/apigen internal/db
  cp -R "$scratch/before/apigen" internal/apigen
  cp -R "$scratch/before/db" internal/db
  exit 1
fi

# The simulator's TypeScript types come from the same contract. Checked when its
# dependencies are installed (make web-install); skipped otherwise.
web=../web
if [[ -x "$web/node_modules/.bin/openapi-typescript" ]]; then
  (cd "$web" && node_modules/.bin/openapi-typescript ../server/api/openapi.yaml -o "$scratch/schema.d.ts" >/dev/null)
  if ! diff -q "$scratch/schema.d.ts" "$web/src/lib/api/schema.d.ts" >/dev/null; then
    echo "web/src/lib/api/schema.d.ts is out of date with api/openapi.yaml (run 'make gen')"
    exit 1
  fi
else
  echo "(web/node_modules missing: simulator types not checked)"
fi
echo "generated code is current"
