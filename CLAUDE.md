# LLM gateway

A small Go service between Chess Coach's backend and the LLM providers: failover, hard daily budgets in Redis, and OpenTelemetry traces and metrics to Grafana. It knows nothing about chess. The approved design is `docs/superpowers/specs/2026-12-14-llm-gateway-design.md`; read it before any task. The plan lives in `docs/superpowers/plans/`.

## Roles (the owner's decision, Dec 14, 2026)

| Model | Role |
| --- | --- |
| Claude Sonnet | Writes the code |
| Claude Opus 5.5 | Runs the session and plans. Reviews every pull request that is not security-sensitive |
| Claude Fable | Reviews security-sensitive pull requests |

- **Security-sensitive** means a pull request that touches any of these:
  - the service token or any auth;
  - request validation;
  - provider adapters or any outbound HTTP;
  - secrets or config loading;
  - budgets, spend or rate limits;
  - the cache;
  - what gets logged or traced;
  - CI or deploy config;
  - a new dependency.
- When unsure, it is security-sensitive.
- The agent that writes something never reviews or merges it. The reviewer merges after approving.

## Only the owner

- Money: any running cost or provider spend, including changes to the daily caps.
- Accounts, keys and Railway variables.
- Deploys.
- The repo's visibility.
- Changes to these rules.

## Git

- Work on a branch per task (`feat/...`, `fix/...`) and open a pull request. Never commit to `main` directly.
- Conventional commit messages (`feat:`, `fix:`, `test:`, `docs:`, `chore:`). No attribution lines.
- Each pull request says what changed, the checks run with their results, and any security notes.
- **This repo is public.** Never commit secrets, `.env` files or keys. Keep `.env.example` to placeholders.

## Code

- Go, standard library first. Approved dependencies: `go-redis` v9, the OpenTelemetry Go SDK and OTLP exporters, and `miniredis` only if a test needs no Lua (real Valkey otherwise). Anything else needs a security-sensitive review.
- Provider calls use plain `net/http`: no provider SDKs, no redirects, no proxy, a timeout and a size-capped read.
- Never log or trace prompt text, answer text, headers or keys. Use fixed codes.
- Validate config and every request at the boundary. Fail closed.

## Tests

- Write the test first, then the code.
- Coverage of at least 80%.
- Tests never call a live provider; they use `httptest` fakes. Redis tests run against a real Valkey in Docker.
- Go is not installed on the owner's Mac: Go and Valkey run in Docker (see the plan for the commands).
