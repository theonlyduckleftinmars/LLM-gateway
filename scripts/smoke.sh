#!/usr/bin/env bash
usage() {
cat <<'USAGE'
Smoke test for a running gateway: healthz, complete, verdict, cached complete.

Usage: GATEWAY_TOKEN=<token> scripts/smoke.sh        (GATEWAY_URL defaults to http://localhost:8080)
Read the token from .env without typing it:
  GATEWAY_TOKEN=$(sed -n 's/^GATEWAY_TOKEN=//p' .env) scripts/smoke.sh

The token is never printed. Make one with:  openssl rand -hex 32
(it must match ^[A-Za-z0-9_-]{43,256}$, so use hex, not base64: + / = are refused).

Steps (see the top of compose.yaml for the full local run):
  1. cp .env.example .env, set GATEWAY_TOKEN in .env, then
     docker compose --profile run up -d
  2. With Ollama on the host (llama3.2:3b pulled): GATEWAY_TOKEN=$(sed -n 's/^GATEWAY_TOKEN=//p' .env) scripts/smoke.sh
     Expected: 200, 200, 204, then cached: true.
     Without Ollama the complete call fails with 503 (all_failed); that is expected.
USAGE
}
set -euo pipefail
case "${1:-}" in -h|--help) usage; exit 0;; esac
: "${GATEWAY_TOKEN:?GATEWAY_TOKEN is required (run with --help)}"
base="${GATEWAY_URL:-http://localhost:8080}"

# The token goes to curl on stdin, never argv, and is never echoed.
call() { # method path [body] -> prints "status" then the body on following lines
  local args=(-sS -m 15 -w '\n%{http_code}' -X "$1" "$base$2" -H @-)
  [ $# -ge 3 ] && args+=(-H 'Content-Type: application/json' -d "$3")
  printf 'Authorization: Bearer %s\n' "$GATEWAY_TOKEN" | curl "${args[@]}"
}
field() { python3 -I -c 'import json,sys; print(json.load(sys.stdin)["data"][sys.argv[1]])' "$1"; }
expect() { # label want got [body]; on a wrong status, print the body (the error envelope) to stderr
  echo "$1: $3"
  [ "$3" = "$2" ] || { echo "unexpected status for $1 (wanted $2)" >&2; [ -z "${4:-}" ] || echo "$4" >&2; exit 1; }
}

out=$(call GET /healthz); expect healthz 200 "${out##*$'\n'}" "${out%$'\n'*}"

req='{"feature":"explain","system":"You are a terse tutor for a board game.","user":"In one sentence, why should a beginner control the center?","max_tokens":120}'
out=$(call POST /v1/complete "$req"); status=${out##*$'\n'}; body=${out%$'\n'*}
expect complete 200 "$status" "$body"
echo "answer: $(printf '%s' "$body" | field text)"
id=$(printf '%s' "$body" | field attempt_id)

out=$(call POST /v1/verdicts "{\"attempt_id\":\"$id\",\"verdict\":\"ok\"}"); expect verdict 204 "${out##*$'\n'}" "${out%$'\n'*}"

out=$(call POST /v1/complete "$req"); status=${out##*$'\n'}; body=${out%$'\n'*}
expect "complete (again)" 200 "$status" "$body"
cached=$(printf '%s' "$body" | field cached)
echo "cached: $cached"
[ "$cached" = "True" ] || { echo "expected cached: true" >&2; exit 1; }
echo "SMOKE OK"
