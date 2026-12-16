#!/usr/bin/env bash
usage() {
cat <<'USAGE'
Load test: the gateway in front of two fake providers (no real spend, no Ollama needed).

Usage: scripts/loadtest.sh        (needs Docker and GATEWAY_TOKEN in .env; see the top of compose.yaml)
Starts valkey, the gateway (GATEWAY_CONFIG=configs/loadtest.json), fake-a and fake-b, then runs:
  1. baseline: 50 rps for 60 s
  2. failover: 50 rps for 60 s; fake-a fails at 20 s and recovers at 40 s
and prints both summaries, then stops the services. Expect fake_b to serve while fake_a fails
(attempts to a cooled-down fake_a are skipped_down) and fake_a to return after it recovers.

To watch it in local Grafana, set OTEL_EXPORTER_OTLP_ENDPOINT in .env and add --profile telemetry
(edit the `up` line below, or start lgtm first: docker compose --profile telemetry up -d lgtm).
The token is never printed.
USAGE
}
set -euo pipefail
case "${1:-}" in -h|--help) usage; exit 0;; esac
cd "$(dirname "$0")/.."
[ -f .env ] && grep -q '^GATEWAY_TOKEN=.' .env || { echo "GATEWAY_TOKEN missing in .env (run with --help)" >&2; exit 1; }

dc() { docker compose --profile run --profile loadtest "$@"; }
trap 'dc down >/dev/null 2>&1 || true' EXIT

# The gateway refuses an Anthropic key that no target uses, so blank the one from .env.
export ANTHROPIC_API_KEY=
GATEWAY_CONFIG=configs/loadtest.json dc up -d valkey gateway fake-a fake-b
echo "waiting for the gateway..."
for _ in $(seq 1 90); do
  curl -fsS -m 2 localhost:8080/healthz >/dev/null 2>&1 && break
  sleep 2
done
curl -fsS -m 2 localhost:8080/healthz >/dev/null || { echo "gateway did not become healthy" >&2; exit 1; }

echo "== baseline: 50 rps for 60 s =="
dc run --rm loadtest -rps 50 -duration 60s
echo "== failover: fake-a fails at 20 s, recovers at 40 s =="
dc run --rm loadtest -rps 50 -duration 60s -fail-url http://fake-a:9000 -fail-at 20s -recover-at 40s
