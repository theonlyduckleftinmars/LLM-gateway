#!/usr/bin/env bash
# Local check: the same steps CI runs. Go runs in Docker (no host Go).
set -euo pipefail
cd "$(dirname "$0")/.."

echo "== gofmt, vet, staticcheck, govulncheck, race tests, coverage gate =="
docker compose run --rm dev sh -c '
set -eu
echo "-- gofmt"; out=$(gofmt -l .); [ -z "$out" ] || { echo "$out"; exit 1; }
echo "-- go vet"; go vet ./...
echo "-- staticcheck"; go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
echo "-- govulncheck"; go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
echo "-- go test -race"; go test -race -coverprofile=cover.out ./internal/... ./cmd/...
echo "-- coverage gate (>= 80.0%)"
total=$(go tool cover -func=cover.out | awk "/^total:/ {sub(\"%\",\"\",\$3); print \$3}")
echo "total coverage: ${total}%"
case "$total" in ""|*[!0-9.]*) echo "no numeric coverage total"; exit 1;; esac
awk -v t="$total" "BEGIN { exit !(t+0 >= 80.0) }" || { echo "coverage below 80.0%"; exit 1; }
'

echo "== markdown guard =="
md=$(git ls-files -z | tr '\0' '\n' | grep -iE '\.(md|markdown|mdx)$' || true)
[ -z "$md" ] || { echo "tracked markdown files:"; echo "$md"; exit 1; }

echo "== gitleaks =="
docker run --rm -v "$PWD:/repo:ro" zricethezav/gitleaks:v8.30.1@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f git /repo
echo "ALL CHECKS PASSED"
