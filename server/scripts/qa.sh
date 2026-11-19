#!/usr/bin/env bash
# Quality gate for server/ (same gates as plantie-go's server-go/scripts/qa.sh, plus a
# generated-code check). Database tests run when TEST_DATABASE_URL is set; `make qa` sets it.
set -euo pipefail
cd "$(dirname "$0")/.."

step() { printf '\n== %s\n' "$*"; }

if [[ -z "${TEST_DATABASE_URL:-}" ]]; then
  echo "TEST_DATABASE_URL is not set: database tests would be skipped. Use 'make qa'." >&2
  exit 1
fi

step "gofmt"
unformatted=$(gofmt -l . | grep -v -E '^internal/(apigen|db)/' || true)
if [[ -n "$unformatted" ]]; then
  echo "not gofmt-ed:"; echo "$unformatted"; exit 1
fi

step "generated code is current"
scripts/gen-check.sh

# The devtools build tag adds the developer endpoints; both variants must pass.
for tags in "" "devtools"; do
  label=${tags:-default}
  step "go build ($label)";    go build -tags "$tags" ./...
  step "go vet ($label)";      go vet -tags "$tags" ./...
  step "staticcheck ($label)"; go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 -tags "$tags" ./...
done

step "go vet (e2e)"; go vet -tags "devtools e2e" ./test/e2e/...

step "go test -race (devtools)"; go test -race -count=1 -tags devtools ./...
step "go test -race (default)";  go test -race -count=1 ./...

step "govulncheck"; go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 -tags devtools ./...

printf '\nALL GATES PASSED\n'
