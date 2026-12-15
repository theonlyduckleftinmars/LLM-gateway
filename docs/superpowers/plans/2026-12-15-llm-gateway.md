# LLM Gateway Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the chess-agnostic Go gateway Chess Coach calls for LLM answers: Haiku first, hard daily budgets in Redis, verdict-driven caching, and OpenTelemetry traces and metrics.

**Architecture:**
- One Go binary with `POST /v1/complete`, `POST /v1/verdicts` and `GET /healthz`.
- A request is validated, then budgets are checked in Valkey (a token bucket per target, daily dollar spend per target and per feature, cooldowns). Then each configured target is tried in order through one of two `net/http` adapters (OpenAI-format and Anthropic).
- Chess Coach reports a verdict on each answer. The verdicts drive metrics and the cross-user cache.

**Tech Stack:**
- Go 1.27.4 (run in Docker; Go is not installed on the owner's Mac);
- `github.com/redis/go-redis/v9`;
- the OpenTelemetry Go SDK with the OTLP/HTTP trace and metric exporters;
- Valkey 9.2.2;
- distroless static for the runtime image;
- GitHub Actions.

**Spec:** `docs/superpowers/specs/2026-12-14-llm-gateway-design.md` (approved Dec 14, 2026). Read it with this plan; section numbers below refer to it.

## Global Constraints

**Module and dependencies**
- Module path: `github.com/theonlyduckleftinmars/LLM-gateway`. Go toolchain: `go 1.27` in `go.mod`, image `golang:1.27.4`.
- Allowed module dependencies only: `github.com/redis/go-redis/v9` and `go.opentelemetry.io/otel` with its `sdk`, `sdk/metric`, `exporters/otlp/otlptrace/otlptracehttp` and `exporters/otlp/otlpmetric/otlpmetrichttp`. Anything else needs a security-sensitive review (`CLAUDE.md`).
- No provider SDKs. Adapters use plain `net/http`: no redirects followed, no proxy, the response read through `io.LimitReader` at 64 KiB (65,536 bytes).

**Never logged or traced**
- Prompt text, answer text, request or response headers, keys, the service token, or a provider's error body. Errors and logs carry fixed codes only.

**Limits**

| What | Value |
| --- | --- |
| Request body | ≤ 16,384 bytes |
| `system` | 1 to 4,000 bytes, valid UTF-8 |
| `user` | 1 to 8,000 bytes, valid UTF-8 |
| `max_tokens` | 1 up to the feature's `max_tokens_cap` |
| `temperature` | optional, 0 to 1 |
| `exclude` | target IDs from the feature's list, no duplicates |
| Verdict `attempt_id` | 32 lowercase hex characters |
| Verdict code | `^[a-z_]{1,32}$` |

**Time**
- Request deadline 10 s (`gateway.Deadline`).
- Per-attempt timeout is the target's `timeout_ms` (6,000 in production).
- Cooldown 60 s after a 429 and 600 s after a 401 or 403.
- Attempt records live 10 minutes. Spend keys expire after 48 hours.
- Days are UTC (`2006-01-02`).

**Money**
- Kept as integer micro-dollars. Cost is `ceil((tokens_in × price_in + tokens_out × price_out) / 1,000,000)`, with prices in micro-dollars per million tokens.
- Without reported usage, the estimate is `tokens_in = (len(system) + len(user)) / 3 + 1` and `tokens_out = max_tokens`.

**Redis**
- Keys are under the prefix `gw:` (tests use a random prefix).
- The gateway's own Valkey runs with `maxmemory-policy noeviction`.
- Any Redis error fails closed: `store_unavailable`, and no provider call.

**HTTP envelope** (Chess Coach's shape)

```json
{"success": true, "data": {...}, "error": null, "meta": null}
{"success": false, "data": null, "error": {"code": "...", "message": "...", "request_id": "..."}, "meta": null}
```

Every response carries an `X-Request-Id` header: 16 random hex characters, also used as `request_id`.

**Error codes and statuses**

| Status | `code` |
| --- | --- |
| 400 | `bad_request` |
| 401 | `unauthorized` |
| 404 | `unknown_attempt` |
| 413 | `payload_too_large` |
| 422 | `invalid_request`, `unknown_verdict` |
| 429 | `budget_exhausted` |
| 500 | `internal_error` |
| 503 | `all_failed`, `store_unavailable` |
| 504 | `deadline` |

Messages are fixed English sentences, one per code.

**Metric instruments** (OTel name → Prometheus name)

| OTel name | Prometheus name | Attributes |
| --- | --- | --- |
| `gateway.requests` | `gateway_requests_total` | `feature`, `outcome` |
| `gateway.attempts` | `gateway_attempts_total` | `feature`, `target`, `result` |
| `gateway.attempt.duration`, unit `s` | `gateway_attempt_duration_seconds` | `target` |
| `gateway.tokens` | `gateway_tokens_total` | `target`, `direction` (`in` or `out`) |
| `gateway.cost.usd` (float) | `gateway_cost_usd_total` | `feature`, `target` |
| `gateway.verdicts` | `gateway_verdicts_total` | `feature`, `target`, `verdict` |

- `outcome` is one of `answered`, `cache_hit`, `budget_exhausted`, `all_failed`, `deadline` or `store_unavailable`.
- Invalid requests are not counted in metrics. A client-sent feature name would make an unbounded label. They appear in the slog line as `invalid_request`.
- `result` is `ok`, a provider code (below), `skipped_budget`, `skipped_rate` or `skipped_cooldown`.

**Provider codes:** `timeout`, `rate_limited`, `server_error`, `client_error`, `auth`, `bad_response`, `truncated`.

**Commands**
- All Go commands run in Docker: `docker compose run --rm dev go …`. Valkey starts with it.
- The full local check is `scripts/check.sh` (Task 2).

## Review Focus

1. **A provider returns 200 but the answer was cut off** (Anthropic `stop_reason: "max_tokens"`, OpenAI `finish_reason: "length"`). It must count as `truncated` and fail over, never be returned. A cut-off sentence can pass Chess Coach's check. Tests: Task 3 (`TestAnthropicTruncated`, `TestOpenAITruncated`) and Task 6 (`TestCompleteTruncatedFailsOver`).
2. **Every target hangs.** The request must end at the 10 s deadline with 504, not after the sum of the per-attempt timeouts. Test: Task 6 (`TestCompleteDeadline`).
3. **Valkey is down mid-life.** 503 `store_unavailable`, and no provider is called. Tests: Task 4 (`TestStoreDown`), Task 6 (`TestCompleteStoreDown`), Task 7 (`TestErrorMapping`).
4. **Hostile or malformed bodies** (oversize, unknown fields, trailing JSON, a string `max_tokens`, invalid UTF-8) get 400, 413 or 422, never 500. Test: Task 7 (`TestBodyRejects`).
5. **A verdict sent twice, late or with an unknown code** is counted once, answers 404 or 422 the second time, and never touches the cache wrongly. Tests: Task 6 (`TestVerdictOnce`, `TestVerdictUnknownCode`) and Task 8.

## Not in this plan

Each of these waits for the owner:
- the Railway deploy and its variables;
- the Grafana Cloud account;
- the Anthropic key;
- the Ollama smoke run;
- Chess Coach's `GatewayExplainer`, which belongs in a Chess Coach session.

## Delivery

- Each task is one branch (`feat/<task-slug>`) and one pull request into `main`, opened with `gh pr create`. The description says what changed, the checks run with their output, and security notes.
- Per `CLAUDE.md`, **Fable** reviews and merges tasks marked *security-sensitive*; **Opus 5.5** reviews and merges the rest. The implementer never merges.
- The next task branches from the updated `main`.
- No commit has attribution lines.

---

### Task 1: Scaffold and config loading *(security-sensitive: config, secrets)*

**Files:**
- Create: `go.mod`, `.gitignore`, `.env.example`, `compose.yaml`, `configs/production.json`, `configs/development.json`
- Create: `internal/config/config.go`, `internal/config/env.go`
- Test: `internal/config/config_test.go`, `internal/config/env_test.go`

**Interfaces:**
- Produces:

```go
package config

var ProviderKeyEnvs = []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GROQ_API_KEY"}

type Env struct{ Environment, Port, GatewayToken, RedisURL, ConfigPath string }
func LoadEnv(getenv func(string) string) (Env, error)
func (e Env) Development() bool

type Target struct {
    ID            string  `json:"-"`
    Adapter       string  `json:"adapter"`  // "openai" | "anthropic"
    BaseURL       string  `json:"base_url"`
    KeyEnv        string  `json:"key_env"`
    Model         string  `json:"model"`
    USDPerMTokIn  float64 `json:"usd_per_mtok_in"`
    USDPerMTokOut float64 `json:"usd_per_mtok_out"`
    USDPerDay     float64 `json:"usd_per_day"`
    PerMinute     int     `json:"per_minute"`
    TimeoutMS     int     `json:"timeout_ms"`
    Key           string  `json:"-"`
}
func (t Target) Timeout() time.Duration
func (t Target) DayCapMicros() int64
func (t Target) CostMicros(tokensIn, tokensOut int) int64

type Feature struct {
    ID           string   `json:"-"`
    Targets      []string `json:"targets"`
    MaxTokensCap int      `json:"max_tokens_cap"`
    USDPerDay    float64  `json:"usd_per_day"`
    CacheDays    int      `json:"cache_days"`
    Verdicts     []string `json:"verdicts"`
}
func (f Feature) DayCapMicros() int64
func (f Feature) AllowsVerdict(v string) bool // "ok" or one of Verdicts

type Config struct {
    Features map[string]Feature `json:"features"`
    Targets  map[string]Target  `json:"targets"`
}
func Load(path string, env Env, getenv func(string) string) (*Config, error)
```

**Exact files:**

`compose.yaml`:

```yaml
services:
  valkey:
    image: valkey/valkey:9.2.2-alpine
    command: ["valkey-server", "--maxmemory-policy", "noeviction", "--save", "", "--appendonly", "no"]
  dev:
    image: golang:1.27.4
    working_dir: /src
    volumes: [".:/src", "gomod:/go/pkg/mod", "gocache:/root/.cache/go-build"]
    environment:
      REDIS_TEST_URL: redis://valkey:6379/0
    depends_on: [valkey]
volumes:
  gomod: {}
  gocache: {}
```

`configs/production.json`: the spec's section 7.4 config, with `"targets": ["haiku"]`, the feature's `usd_per_day` at `0.10`, and only the `haiku` target.

`configs/development.json`:
- feature `explain` with targets `["ollama"]`, `max_tokens_cap` 200, `usd_per_day` 1.0, `cache_days` 30, and the same 12 verdicts;
- target `ollama`: adapter `openai`, `base_url` `http://host.docker.internal:11434/v1`, `key_env` `""`, `model` `llama3.2:3b`, prices 0, `usd_per_day` 1.0, `per_minute` 600, `timeout_ms` 30000.

`.gitignore`: `.env`, `cover.out`, `/gateway`. `.env.example`: every variable from `LoadEnv` and `ProviderKeyEnvs` with placeholder values.

**Validation rules.** `Load` returns an error for each of these. The error message names the field and never includes a key's value.
- **Parsing:** unknown JSON fields (`DisallowUnknownFields`).
- **IDs:** a feature or target ID not matching `^[a-z0-9][a-z0-9_-]{0,31}$`.
- **Features:**
  - no features, or a feature with no targets;
  - a target listed twice in one feature, or not defined;
  - a defined target that no feature uses;
  - `max_tokens_cap` outside 1 to 4096; `usd_per_day` ≤ 0; `cache_days` outside 0 to 90;
  - a verdict equal to `ok`, not matching `^[a-z_]{1,32}$`, or listed twice.
- **Targets:**
  - an `adapter` other than `openai` or `anthropic`;
  - `base_url` not parseable, with userinfo, query or fragment, or not `https` (`http` is allowed only when `env.Development()`);
  - an empty `model` or one over 128 bytes;
  - a negative price; `usd_per_day` ≤ 0;
  - `per_minute` outside 1 to 10000; `timeout_ms` outside 100 to 30000.
- **Keys:**
  - `key_env` must match `^[A-Z][A-Z0-9_]{1,63}$`. It may be empty only for an `openai` target in development.
  - The key's value from `getenv` is required when `key_env` is set: 1 to 512 bytes, no whitespace or control characters.
  - Any name in `ProviderKeyEnvs` that is set but used by no target is refused (a stray key).

`LoadEnv` rules:
- `ENVIRONMENT` is `development` or `production`.
- `GATEWAY_TOKEN` matches `^[A-Za-z0-9_-]{43,256}$`.
- `REDIS_URL` parses with `redis.ParseURL` and uses `redis://` or `rediss://`.
- `GATEWAY_CONFIG` is non-empty.
- `PORT` defaults to `8080` and must be 1 to 65535.

- [ ] **Step 1: Write the failing tests**

`config_test.go`:
- `TestLoadProductionConfig`: loads `../../configs/production.json` with `ANTHROPIC_API_KEY=sk-test` and asserts:
  - `Features["explain"].Targets` is `["haiku"]`, `MaxTokensCap` 200, `DayCapMicros()` 100000, `CacheDays` 30, `len(Verdicts)` 12;
  - `Targets["haiku"].Model` is `"claude-haiku-5-5"`, `Key` is `"sk-test"`, `Timeout()` is `6*time.Second`, `DayCapMicros()` is 100000.
- `TestCostMicros`, with the haiku prices: `CostMicros(500,120) == 110`; `CostMicros(1,0) == 1` (rounds up); `CostMicros(0,0) == 0`.
- `TestLoadDevelopmentAllowsHTTPWithoutKey`: `configs/development.json` loads with a development `Env` and an empty `getenv`. The same file with a production `Env` fails.
- `TestLoadRejects`: a table of one-field mutations of a valid config, one case per validation rule above. Each asserts `err != nil` and that `err.Error()` does not contain the key value `sk-secret-value`.

`env_test.go`:
- `TestLoadEnv`: valid production values give `Port == "8080"` and `Development() == false`.
- `TestLoadEnvRejects`: one case per `LoadEnv` rule. Each asserts that the error does not contain the token value.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `docker compose run --rm dev go test ./internal/config/...`
Expected: FAIL (`undefined: Load`, `undefined: LoadEnv`).

- [ ] **Step 3: Implement `LoadEnv`, `Load` and the `Target` and `Feature` methods**

Decode with `json.Decoder.DisallowUnknownFields`. Set `ID` from the map keys. Convert dollars to micro-dollars with `math.Round(x * 1e6)`. `CostMicros` uses integer maths per Global Constraints.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `docker compose run --rm dev go test -race ./internal/config/...`
Expected: PASS.

- [ ] **Step 5: Commit, push and open the pull request** (`feat/config`; reviewer: Fable)

---

### Task 2: CI and the local check *(security-sensitive: CI)*

**Files:**
- Create: `.github/workflows/ci.yml`, `scripts/check.sh`

**`scripts/check.sh`** (executable, `set -euo pipefail`) runs, in order:
1. `gofmt -l .`, failing on any output;
2. `go vet ./...`;
3. `staticcheck ./...`;
4. `govulncheck ./...`;
5. `go test -race -coverprofile=cover.out ./internal/...`;
6. a coverage gate that fails below 80.0% on the `total:` line of `go tool cover -func=cover.out`.

It runs steps 1 to 6 inside `docker compose run --rm dev sh -c '…'`. Tools run as `go run honnef.co/go/tools/cmd/staticcheck@<pinned>` and `go run golang.org/x/vuln/cmd/govulncheck@<pinned>`, each pinned to its latest release tag. Step 7 is Gitleaks: `docker run --rm -v "$PWD:/repo" zricethezav/gitleaks:v8.30.1 git /repo`.

**`.github/workflows/ci.yml`:**
- On `pull_request` and on `push` to `main`, with `permissions: contents: read`.
- **One job:**
  - a `valkey/valkey:9.2.2-alpine` service on port 6379;
  - `REDIS_TEST_URL=redis://localhost:6379/0`;
  - `actions/checkout` and `actions/setup-go` (go-version `1.27.4`), each pinned to a full commit SHA with the version in a trailing comment;
  - then the same six checks and Gitleaks as `check.sh`, run directly rather than through compose. Checkout needs `fetch-depth: 0` for Gitleaks.

- [ ] **Step 1: Write `scripts/check.sh` and the workflow**
- [ ] **Step 2: Run the local check**

Run: `scripts/check.sh`
Expected: every step passes. Coverage is at least 80% (Task 1's package only).

- [ ] **Step 3: Push the branch and confirm CI**

Run: `gh pr create …`, then `gh pr checks --watch`
Expected: the job passes.

- [ ] **Step 4: Pull request** (`chore/ci`; reviewer: Fable)

---

### Task 3: Provider adapters *(security-sensitive: outbound HTTP, keys)*

**Files:**
- Create: `internal/provider/provider.go`, `internal/provider/client.go`, `internal/provider/openai.go`, `internal/provider/anthropic.go`
- Test: `internal/provider/openai_test.go`, `internal/provider/anthropic_test.go`, `internal/provider/client_test.go`

**Interfaces:**
- Consumes: `config.Target` (Task 1).
- Produces:

```go
package provider

type Request struct {
    System, User string
    MaxTokens    int
    Temperature  *float64
}
// Result's token fields are set whenever a 200 body reported usage, even when err != nil.
type Result struct {
    Text                string
    TokensIn, TokensOut int
    UsageKnown          bool
}
type Code string
const (
    Timeout     Code = "timeout"
    RateLimited Code = "rate_limited"
    ServerError Code = "server_error"
    ClientError Code = "client_error"
    Auth        Code = "auth"
    BadResponse Code = "bad_response"
    Truncated   Code = "truncated"
)
// Status is the HTTP status received: 200 for Truncated or BadResponse from a 200 body, the 3xx/4xx/5xx code otherwise, 0 when no response arrived.
type Error struct{ Code Code; Status int }
func (e *Error) Error() string // returns string(e.Code) only
type Adapter interface{ Call(ctx context.Context, r Request) (Result, error) }
const MaxResponseBytes = 64 << 10
func NewClient() *http.Client // CheckRedirect returns http.ErrUseLastResponse; Transport.Proxy nil
func New(t config.Target, c *http.Client) (Adapter, error)
```

**Mapping in both adapters:**
- HTTP status:
  - 429 → `RateLimited`; 401 and 403 → `Auth`; other 4xx → `ClientError`;
  - 5xx (including 529) → `ServerError`; 3xx → `BadResponse` (never followed);
  - a context deadline or net timeout → `Timeout`.
- A 200 body:
  - over `MaxResponseBytes`, malformed JSON, or text that is empty after `strings.TrimSpace` → `BadResponse`;
  - cut off → `Truncated`.
- `Result.Text` is trimmed.

**OpenAI format:**
- `POST {base_url}/chat/completions`, with `Authorization: Bearer <key>` only when the key is non-empty.
- Body: `model`; `messages` (system, then user); `max_tokens`; `temperature` only when set.
- Reads `choices[0].message.content`, `usage.prompt_tokens` and `usage.completion_tokens`. `finish_reason` `"length"` → `Truncated`.

**Anthropic:**
- `POST {base_url}/v1/messages`, with headers `x-api-key`, `anthropic-version: 2026-10-21` and `content-type: application/json`.
- Body: `{"model", "system", "max_tokens", "messages": [{"role": "user", "content": <user>}], "thinking": {"type": "disabled"}}`. **Never** `temperature`: Haiku 5.5 returns 400 for it.
- Text is all `content` blocks of `type` `"text"`, joined. Usage is `usage.input_tokens` and `usage.output_tokens`.
- `stop_reason` `"max_tokens"` or `"model_context_window_exceeded"` → `Truncated`. `"refusal"` (an HTTP 200) → `BadResponse`. An `"end_turn"` with no text is already `BadResponse` by the empty-text rule.
- Without `temperature`, Haiku uses its default of 1.0. Chess Coach's 0.2 applies only to OpenAI-format targets.

- [ ] **Step 1: Write the failing tests**

`openai_test.go` (`httptest.Server`):
- `TestOpenAIRequestBody`:
  - the path is `/chat/completions` and the header is `Bearer k`;
  - the decoded body equals `{"model":"m","messages":[{"role":"system","content":"S"},{"role":"user","content":"U"}],"max_tokens":120,"temperature":0.2}`;
  - with an empty key, no `Authorization` header is sent.
- `TestOpenAIOmitsTemperatureWhenNil`.
- `TestOpenAISuccess`: content `"  Hi.  "` and usage 10/3 give `Result{Text:"Hi.", TokensIn:10, TokensOut:3, UsageKnown:true}` with a nil error.
- `TestOpenAITruncated`: `finish_reason` `"length"` gives `*Error{Code: Truncated}`, and `Result.TokensOut` is still set.

`anthropic_test.go`:
- `TestAnthropicRequestBody`:
  - the path is `/v1/messages` and the headers are `x-api-key: k` and `anthropic-version: 2026-10-21`;
  - the decoded body equals `{"model":"claude-haiku-5-5","system":"S","max_tokens":120,"messages":[{"role":"user","content":"U"}],"thinking":{"type":"disabled"}}`, even when `Request.Temperature` is set.
- `TestAnthropicSuccess`: blocks `[{"type":"text","text":"A."},{"type":"text","text":" B."}]` give `"A. B."`, with usage read from `input_tokens` and `output_tokens`.
- `TestAnthropicTruncated`: `stop_reason` `"max_tokens"` and `"model_context_window_exceeded"` each give `Truncated`.
- `TestAnthropicRefusal`: `stop_reason` `"refusal"` gives `BadResponse`.

`client_test.go`: table-driven over both adapters.
- Statuses: 429, 401, 403, 400, 404, 500 and 529 map as above, with `Error.Status` set.
- A 302 to a second server: the result is `BadResponse`, and the second server's hit count is 0.
- A body of 65,537 bytes, malformed JSON, and whitespace-only text each give `BadResponse`.
- A handler sleeping 200 ms under a 50 ms context gives `Timeout`.
- A 500 whose body is `secret-provider-detail`: `err.Error()` is `"server_error"` and does not contain that text.
- `TestNewRejectsUnknownAdapter`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `docker compose run --rm dev go test ./internal/provider/...`
Expected: FAIL (undefined symbols).

- [ ] **Step 3: Implement `provider.go`, `client.go`, `openai.go` and `anthropic.go`**
- [ ] **Step 4: Run `scripts/check.sh`**

Expected: PASS, coverage at least 80%.

- [ ] **Step 5: Pull request** (`feat/provider-adapters`; reviewer: Fable)

---

### Task 4: Valkey store: buckets, spend, cooldowns, attempts *(security-sensitive: budgets)*

**Files:**
- Create: `internal/store/store.go`, `internal/store/bucket.go`, `internal/store/bucket.lua`, `internal/store/spend.go`, `internal/store/attempt.go`
- Create: `internal/testutil/redis.go`
- Test: `internal/store/store_test.go`

**Interfaces:**
- Produces:

```go
package store

const AttemptTTL = 10 * time.Minute
const SpendTTL = 48 * time.Hour

func TargetScope(id string) string  // "target:" + id
func FeatureScope(id string) string // "feature:" + id

type Store struct{ /* rdb, prefix, now */ }
func New(rdb *redis.Client, prefix string, now func() time.Time) *Store
func (s *Store) Ping(ctx context.Context) error
func (s *Store) TakeToken(ctx context.Context, target string, perMinute int) (bool, error)
func (s *Store) Spent(ctx context.Context, scope string) (int64, error)                // today's UTC micro-dollars
func (s *Store) Charge(ctx context.Context, micros int64, scopes ...string) error       // INCRBY + EXPIRE SpendTTL, pipelined
func (s *Store) Cooling(ctx context.Context, target string) (bool, error)
func (s *Store) Cool(ctx context.Context, target string, d time.Duration) error          // SET PX
type Attempt struct {
    Feature, Target, Provider, Model, CacheKey, Text string
    Cached                                           bool
}
func (s *Store) SaveAttempt(ctx context.Context, id string, a Attempt) error             // JSON, PX AttemptTTL
func (s *Store) TakeAttempt(ctx context.Context, id string) (Attempt, bool, error)      // GETDEL; (zero, false, nil) when absent

package testutil
// Redis returns a client for REDIS_TEST_URL and a unique key prefix "test:<16 hex>:".
// It fails the test when REDIS_TEST_URL is unset, and on cleanup deletes the prefix's keys (SCAN + DEL) and closes the client.
func Redis(t *testing.T) (*redis.Client, string)
```

**Keys:** `{prefix}bucket:{target}`, `{prefix}spend:{scope}:{YYYY-MM-DD}`, `{prefix}cool:{target}`, `{prefix}attempt:{id}`.

**`bucket.lua`** (embedded with `//go:embed`, run with `redis.NewScript`). It uses the server clock, so several gateway instances agree:

```lua
local cap = tonumber(ARGV[1])
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local b = redis.call('HMGET', KEYS[1], 'tokens', 'ts')
local tokens = tonumber(b[1]) or cap
local ts = tonumber(b[2]) or now
tokens = math.min(cap, tokens + (now - ts) * cap / 60000)
local ok = 0
if tokens >= 1 then tokens = tokens - 1; ok = 1 end
redis.call('HSET', KEYS[1], 'tokens', tostring(tokens), 'ts', tostring(now))
redis.call('PEXPIRE', KEYS[1], 120000)
return ok
```

- [ ] **Step 1: Write the failing tests** (`store_test.go`, real Valkey through `testutil.Redis`)
- `TestTakeTokenCapacity`: with `perMinute` 3, the results are `true, true, true, false`.
- `TestTakeTokenRefills`: with `perMinute` 600, call until the first `false`, at most 700 calls. Tokens refill while draining, so assert the count of `true` is between 600 and 610. Then after `time.Sleep(250 * time.Millisecond)`, the next call is `true`.
- `TestTakeTokenPerTarget`: draining `a` leaves `b` at `true`.
- `TestSpendDayRollover`:
  - `now` is `2026-12-15T23:59:00Z`; `Charge(110, TargetScope("haiku"), FeatureScope("explain"))` makes both `Spent` values 110;
  - the key's `PTTL` is between 47 h and 48 h;
  - with `now` at `2026-12-16T00:00:01Z`, `Spent` is 0.
- `TestCooling`: after `Cool(150ms)`, `Cooling` is true; after 200 ms it is false.
- `TestAttemptTakenOnce`: after `SaveAttempt`, `TakeAttempt` returns the equal struct and `true`; a second call returns `false` and a nil error. The key's `PTTL` after saving is between 9 min 59 s and 10 min.
- `TestStoreDown`: a `Store` on `redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})`. Every method returns a non-nil error.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `docker compose run --rm dev go test ./internal/store/...`
Expected: FAIL.

- [ ] **Step 3: Implement the store**
- [ ] **Step 4: Run `scripts/check.sh`**

Expected: PASS.

- [ ] **Step 5: Pull request** (`feat/store`; reviewer: Fable)

---

### Task 5: Telemetry *(security-sensitive: what gets traced)*

**Files:**
- Create: `internal/telemetry/telemetry.go`
- Test: `internal/telemetry/telemetry_test.go`

**Interfaces:**
- Produces:

```go
package telemetry

type Telemetry struct {
    Tracer trace.Tracer
    // unexported instruments and shutdown func
}
func New(tp trace.TracerProvider, mp metric.MeterProvider, shutdown func(context.Context) error) (*Telemetry, error)
// Setup uses OTLP/HTTP exporters (reading the standard OTEL_EXPORTER_OTLP_* variables) when
// OTEL_EXPORTER_OTLP_ENDPOINT is set, else no-op providers. Resource: service.name "llm-gateway".
func Setup(ctx context.Context, getenv func(string) string) (*Telemetry, error)
func (t *Telemetry) Shutdown(ctx context.Context) error
func (t *Telemetry) Request(ctx context.Context, feature, outcome string)
type AttemptRecord struct {
    Feature, Target, Result string
    Seconds                 float64
    TokensIn, TokensOut     int
    CostMicros              int64
}
func (t *Telemetry) Attempt(ctx context.Context, r AttemptRecord)
func (t *Telemetry) Verdict(ctx context.Context, feature, target, verdict string)
```

Instrument names, units and attributes are exactly those in Global Constraints. `Attempt` records tokens and cost only when they are above zero.

- [ ] **Step 1: Write the failing tests** (`sdkmetric.NewManualReader`, `tracetest.NewInMemoryExporter`)
- `TestRecordsMetrics`:
  - `Request("explain","answered")` makes `gateway.requests{feature=explain,outcome=answered}` = 1;
  - `Attempt({explain, haiku, ok, 0.8, 500, 120, 110})` gives attempts 1, tokens `in` 500 and `out` 120, cost 0.00011, and one histogram observation;
  - `Verdict("explain","haiku","move")` makes `gateway.verdicts{verdict=move}` = 1.
- `TestSetupWithoutEndpointIsNoop`: with an empty `getenv`, `Setup` returns a non-nil `*Telemetry`, and `Shutdown` returns nil.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `docker compose run --rm dev go test ./internal/telemetry/...`
Expected: FAIL.

- [ ] **Step 3: Implement**
- [ ] **Step 4: Run `scripts/check.sh`**

Expected: PASS.

- [ ] **Step 5: Pull request** (`feat/telemetry`; reviewer: Fable)

---

### Task 6: Gateway core: validate, failover, verdicts *(security-sensitive: budgets, failover)*

**Files:**
- Create: `internal/gateway/gateway.go`, `internal/gateway/validate.go`, `internal/gateway/verdict.go`
- Create: `internal/testutil/provider.go`
- Test: `internal/gateway/gateway_test.go`, `internal/gateway/validate_test.go`

**Interfaces:**
- Consumes: `config.Config`, `config.Target.CostMicros` and `Timeout` (Task 1); `provider.Adapter`, `provider.Request`, `provider.Result` and `*provider.Error` (Task 3); `store.Store` and `store.Attempt` (Task 4); `telemetry.Telemetry` (Task 5).
- Produces:

```go
package gateway

const Deadline = 10 * time.Second
const RateLimitCooldown = 60 * time.Second
const AuthCooldown = 10 * time.Minute

type Ask struct {
    Feature, System, User string
    MaxTokens             int
    Temperature           *float64
    Exclude               []string
}
type Answer struct {
    Text, AttemptID, Target, Provider, Model string // Provider = target's adapter name
    Cached                                   bool
}
type ValidationError struct{ Field string }
func (e *ValidationError) Error() string // "invalid " + Field

var (
    ErrBudget         = errors.New("budget_exhausted")
    ErrAllFailed      = errors.New("all_failed")
    ErrDeadline       = errors.New("deadline")
    ErrStore          = errors.New("store_unavailable")
    ErrUnknownAttempt = errors.New("unknown_attempt")
    ErrUnknownVerdict = errors.New("unknown_verdict")
)

type Gateway struct{ /* ... */ }
func New(cfg *config.Config, adapters map[string]provider.Adapter, st *store.Store, tel *telemetry.Telemetry, deadline time.Duration) *Gateway
func (g *Gateway) Validate(a Ask) error // *ValidationError, per Global Constraints' limits
func (g *Gateway) Complete(ctx context.Context, a Ask) (Answer, error)
func (g *Gateway) Verdict(ctx context.Context, attemptID, verdict string) error

package testutil
// OpenAIServer starts an httptest server whose handler is h, closed on cleanup, and returns its URL.
func OpenAIServer(t *testing.T, h http.HandlerFunc) string
// ChatReply writes an OpenAI-format 200 with the given text, finish_reason "stop" and usage.
func ChatReply(w http.ResponseWriter, text string, tokensIn, tokensOut int)
```

**`Complete`** (assumes `Validate` passed). Spec section 7.3, with no cache in this task.
1. Under a context with `g.deadline`, open span `gateway.complete` with attributes `feature` and the final `outcome`, and no text.
2. If the feature's `Spent` is at least `DayCapMicros()`, return `ErrBudget`.
3. **For each target** in the feature's order that is not in `Exclude`:
   - **Skip it** (and record an attempt with `skipped_cooldown`, `skipped_budget` or `skipped_rate`) when it is `Cooling`, when its `Spent` is at least its `DayCapMicros()`, or when `TakeToken` returns false. Check in that order.
   - **Otherwise call the adapter** under `context.WithTimeout(ctx, target.Timeout())`, inside child span `gateway.attempt` (attributes: target, provider, model, result, status, tokens, cost).
   - **Charge** the target and the feature:
     - after a 200 response (usage, or the estimate when `UsageKnown` is false, including `Truncated` and `BadResponse` results that reported usage);
     - the estimate after a `Timeout`;
     - nothing for other errors.
   - **Cool down:** `RateLimited` → `Cool(RateLimitCooldown)`; `Auth` → `Cool(AuthCooldown)` and an slog warning `provider_auth target=<id>`.
   - **Success:** save the `store.Attempt` under a 32-hex ID from `crypto/rand` and return the `Answer`.
4. **Store writes after a provider call** (`Charge`, `Cool`, `SaveAttempt`) run under `context.WithTimeout(context.WithoutCancel(ctx), time.Second)`. A spent request deadline must never lose a charge or turn into `ErrStore`.
5. **End states:**
   - the deadline context done → `ErrDeadline`, checked before mapping any error to `ErrStore`;
   - any other store error at any point → `ErrStore`, with no further provider calls;
   - every non-excluded target skipped → `ErrBudget`;
   - otherwise (including everything excluded) → `ErrAllFailed`.
   - Record `telemetry.Request` with the matching outcome.

**`Verdict`:** `TakeAttempt` (absent → `ErrUnknownAttempt`). If `!feature.AllowsVerdict(v)`, return `ErrUnknownVerdict`; the attempt stays consumed. Otherwise call `telemetry.Verdict`.

- [ ] **Step 1: Write the failing tests**

`gateway_test.go`: real Valkey; targets are `openai`-adapter `config.Target`s pointing at `testutil.OpenAIServer`; telemetry is in memory; hit counts per server.
- `TestCompleteFirstTargetAnswers`:
  - the `Answer` has `Text` "Hi.", `Target` "a", `Provider` "openai", `Cached` false, and an `AttemptID` matching `^[0-9a-f]{32}$`;
  - target and feature `Spent` both equal `CostMicros(10,3)`.
- `TestCompleteFailsOver`: one sub-test each for `a` answering 500, 429 (afterwards `Cooling(a)` is true), 401 (cooling, with `PTTL` above 9 min) and a timeout. In each case `b` answers.
- `TestCompleteTruncatedFailsOver`: `a` answers `finish_reason` `"length"` with usage 10/200. `b` answers, and `a`'s spend equals `CostMicros(10,200)`.
- `TestCompleteChargesEstimateOnTimeout`.
- `TestCompleteExclude`: `Exclude ["a"]` calls only `b`. Excluding both gives `ErrAllFailed` with zero hits.
- `TestCompleteFeatureBudgetSpent`: after charging the feature its full cap, the result is `ErrBudget` with zero hits.
- `TestCompleteTargetBudgetSpent`: `a` at its cap is skipped and `b` answers. With both at their caps, `ErrBudget`.
- `TestCompleteRateBucketEmpty`: one target with `per_minute` 1; the second call gives `ErrBudget`.
- `TestCompleteAllFail`: both answer 500 → `ErrAllFailed`.
- `TestCompleteDeadline`: deadline 300 ms; both targets have `timeout_ms` 250 and handlers that sleep 1 s. The result is `ErrDeadline`, and the elapsed time is under 450 ms.
- `TestCompleteStoreDown`: the store is on `127.0.0.1:1` → `ErrStore`, with zero hits.
- `TestVerdictOnce`: `Complete`, then `Verdict(id,"ok")` is nil and a second call gives `ErrUnknownAttempt`. `gateway.verdicts{verdict=ok}` is 1.
- `TestVerdictUnknownCode`: `Verdict(id,"nonsense")` gives `ErrUnknownVerdict`.
- `TestNoTextInTelemetry`: with system `SYS-SECRET`, user `USER-SECRET` and answer `ANSWER-SECRET`, no span name, attribute or event, and no metric attribute, contains any of the three.

`validate_test.go`: each case gives a `*ValidationError` naming the field:
- an unknown feature; an empty `system`; a `system` of 4,001 bytes; a `user` of 8,001 bytes; invalid UTF-8 in `user`;
- `max_tokens` 0 and 201; `temperature` -0.1 and 1.1;
- an unknown excluded target; a duplicate excluded target.

A valid `Ask` gives nil.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `docker compose run --rm dev go test ./internal/gateway/...`
Expected: FAIL.

- [ ] **Step 3: Implement**
- [ ] **Step 4: Run `scripts/check.sh`**

Expected: PASS.

- [ ] **Step 5: Pull request** (`feat/gateway-core`; reviewer: Fable)

---

### Task 7: HTTP API, main and the Docker image *(security-sensitive: auth, validation)*

**Files:**
- Create: `internal/api/api.go`, `internal/api/envelope.go`
- Create: `cmd/gateway/main.go`, `Dockerfile`, `.dockerignore`
- Test: `internal/api/api_test.go`, `cmd/gateway/main_test.go`

**Interfaces:**
- Consumes: `gateway.Gateway`, `gateway.Ask`, `gateway.Answer`, the `gateway.Err*` values and `*gateway.ValidationError` (Task 6); `config.LoadEnv`/`Load` (Task 1); `provider.New`/`NewClient` (Task 3); `store.New` (Task 4); `telemetry.Setup` (Task 5).
- Produces:

```go
package api
func NewHandler(g *gateway.Gateway, token string, ping func(context.Context) error, log *slog.Logger) http.Handler

package main
func run(ctx context.Context, getenv func(string) string, stdout io.Writer) error
```

**Routes** (`http.ServeMux`):
- **`POST /v1/complete`:**
  - JSON fields `feature`, `system`, `user`, `max_tokens`, `temperature`, `exclude`;
  - 200 `data` holds `text`, `attempt_id`, `target`, `provider`, `model` and `cached`.
- **`POST /v1/verdicts`:** fields `attempt_id` and `verdict`; answers 204 with no body.
- **`GET /healthz`:** no auth. 200 `{"success":true,"data":{"redis":"ok"},…}`, or 503 `store_unavailable` when `ping` fails within 200 ms.

**Rules:**
- **Auth:** `/v1/*` requires exactly `Authorization: Bearer <token>`, compared with `crypto/subtle.ConstantTimeCompare`; anything else is 401.
- **Body:**
  - `http.MaxBytesReader` at 16,384 bytes → 413;
  - a raw body that is not valid UTF-8 (`utf8.Valid`, checked before decoding, because `encoding/json` silently replaces invalid bytes) → 422 `invalid_request`;
  - malformed JSON, unknown fields, wrong JSON types or trailing data after the object → 400;
  - `gateway.Validate` failures and a bad `attempt_id` or verdict format → 422 `invalid_request`.
- **Errors:** mapped per Global Constraints.
- **Logging:** one slog JSON line per request, with `request_id`, `route`, `status`, `code` and `duration_ms` only.

**`run`:**
- `LoadEnv`, then `Load`, then a `provider.New` per target (one shared `NewClient()`);
- `redis.ParseURL`, then a startup `Ping` (an error returns);
- `telemetry.Setup`, then `store.New(rdb, "gw:", time.Now)`, then `gateway.New(…, gateway.Deadline)`;
- an `http.Server` on `"[::]:"+PORT` with `ReadHeaderTimeout` 5 s, `ReadTimeout` 10 s, `WriteTimeout` 15 s and `IdleTimeout` 60 s;
- on `ctx` done, `Shutdown` with a 10 s grace, then `telemetry.Shutdown`.
- `main` calls `run` under `signal.NotifyContext(SIGINT, SIGTERM)` and exits 1 on error, printing only the error code.

**`Dockerfile`:**
- Build stage `golang:1.27.4`: `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /gateway ./cmd/gateway`.
- Runtime stage `gcr.io/distroless/static-debian12:nonroot`, both images pinned by digest.
- Copy `configs/production.json` to `/config/production.json`; set `ENV GATEWAY_CONFIG=/config/production.json`, `USER nonroot:nonroot` and `ENTRYPOINT ["/gateway"]`.
- `.dockerignore`: `.git`, `.env`, `docs`, `cover.out`.

- [ ] **Step 1: Write the failing tests**

`api_test.go`: a real gateway as in Task 6, through `httptest.NewServer(NewHandler(...))`.
- `TestCompleteHappyPath`: 200; `success` true; `data.text` "Hi."; `data.attempt_id` is 32 hex; the `X-Request-Id` header is 16 hex.
- `TestAuth`: each of these gets 401 `unauthorized`:
  - no header; a wrong token; the token plus `x`;
  - `bearer <token>` (lowercase scheme); `Bearer  <token>` (two spaces).

  `/healthz` with no header gets 200.
- `TestBodyRejects`:
  - 16,385 bytes → 413 `payload_too_large`;
  - an unknown field → 400 `bad_request`;
  - `{…}{}` → 400;
  - `"max_tokens":"120"` → 400; `"max_tokens":1.5` → 400;
  - an empty body → 400;
  - invalid UTF-8 in `user` (raw bytes `\xff` inside the JSON string) → 422 `invalid_request`;
  - in every case, the status is not 500.
- `TestErrorMapping`:
  - a spent feature budget → 429 `budget_exhausted`;
  - both targets 500 → 503 `all_failed`;
  - the store on `127.0.0.1:1` → 503 `store_unavailable`;
  - a hanging target with a 300 ms deadline → 504 `deadline`.
- `TestVerdictEndpoint`:
  - `ok` gives 204; the same again gives 404 `unknown_attempt`;
  - a verdict `nonsense` on a fresh attempt gives 422 `unknown_verdict`;
  - an `attempt_id` of `"xyz"` gives 422 `invalid_request`.
- `TestHealthz`: 200 when `ping` succeeds; 503 `store_unavailable` when it errors.
- `TestLogsHoldNoText`: slog writes to a buffer. After happy, refused and 401 requests carrying `SYS-SECRET`, `USER-SECRET`, the answer `ANSWER-SECRET` and the token, the buffer contains none of them.

`main_test.go`:
- `TestRunRejectsBadEnv`: `run` with an empty `getenv` returns an error.
- `TestRunServesHealthz`: `run` with a valid development env, a temp config pointing at a `testutil.OpenAIServer`, `REDIS_URL` from `REDIS_TEST_URL` and `PORT` 18080. `/healthz` returns 200; cancelling `ctx` makes `run` return nil.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `docker compose run --rm dev go test ./internal/api/... ./cmd/...`
Expected: FAIL.

- [ ] **Step 3: Implement the API, `run`, `main` and the Dockerfile**
- [ ] **Step 4: Verify**

Run: `scripts/check.sh`, then `docker build -t llm-gateway .`
Expected: the check passes and the image builds.

- [ ] **Step 5: Pull request** (`feat/api`; reviewer: Fable)

---

### Task 8: Cross-user cache *(security-sensitive: cache)*

**Files:**
- Create: `internal/store/cache.go`, `internal/gateway/cache.go`
- Modify: `internal/gateway/gateway.go` (`Complete`), `internal/gateway/verdict.go`
- Test: `internal/store/cache_test.go`, `internal/gateway/cache_test.go`

**Interfaces:**
- Consumes: Tasks 4 and 6.
- Produces:

```go
package store
func (s *Store) CacheGet(ctx context.Context, key string) (string, bool, error)
func (s *Store) CachePut(ctx context.Context, key, text string, ttl time.Duration) error
func (s *Store) CacheDelete(ctx context.Context, key string) error

package gateway
// CacheKey is hex sha256 over the fields in this order, each written as "<len>:<bytes>":
// feature, the feature's target models joined by ",", system, user, decimal max_tokens.
func CacheKey(feature string, models []string, system, user string, maxTokens int) string
```

**Behaviour** (spec section 7.6):
- **When `CacheDays` > 0:**
  - every saved attempt carries the `CacheKey`;
  - when `Exclude` is empty, `Complete` reads the cache before the budget check.
- **A cache hit:**
  - saves a new attempt with `Cached: true`, the stored text, `Target` `"cache"` (so verdict metrics show cached answers as their own target), and provider and model empty;
  - records outcome `cache_hit`;
  - returns `Answer{Cached: true}`;
  - is not charged.
- **Verdicts:**
  - `ok` on an attempt that was not cached and has a `CacheKey` → `CachePut` with a TTL of `CacheDays × 24h`;
  - any refusal on a cached attempt → `CacheDelete`.
- **Keys:** `{prefix}cache:{key}`.

- [ ] **Step 1: Write the failing tests**
- `TestCacheHitAfterOkVerdict`: `Complete`, then `Verdict ok`, then `Complete` again. The second answer has `Cached` true and the same text; the provider was hit once; the `AttemptID` is new.
- `TestNoCacheWithoutVerdict`: two `Complete` calls give two provider hits.
- `TestRefusedAnswerNotCached`: `Verdict "move"` → the next `Complete` hits the provider.
- `TestRefusalOfCachedAnswerEvicts`: a cached answer refused with `"word"` → the next `Complete` hits the provider.
- `TestRetrySkipsCache`: with a cached answer, `Complete` with `Exclude ["b"]` still hits target `a`.
- `TestCacheOffWhenZeroDays`.
- `TestCacheTTL`: after `ok`, the key's `PTTL` is between 29 d 23 h and 30 d.
- `TestCacheKey`:
  - equal inputs give equal keys;
  - a different model or `max_tokens` changes the key;
  - `CacheKey("explain",["m"],"ab","c",1) != CacheKey("explain",["m"],"a","bc",1)`.
- `TestCacheStoreErrors` (store test): every cache method on `127.0.0.1:1` errors.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `docker compose run --rm dev go test ./internal/...`
Expected: FAIL.

- [ ] **Step 3: Implement**
- [ ] **Step 4: Run `scripts/check.sh`**

Expected: PASS.

- [ ] **Step 5: Pull request** (`feat/cache`; reviewer: Fable)

---

### Task 9: Local run, smoke script, dashboard and README *(reviewer: Opus 5.5)*

**Files:**
- Modify: `compose.yaml`: add a `gateway` service (profile `run`) and an `lgtm` service (profile `telemetry`, image `grafana/otel-lgtm` pinned by tag, ports 3000 and 4318).
  - **`gateway`:** image `golang:1.27.4`; command `go run ./cmd/gateway`; `env_file: .env`; `ENVIRONMENT=development`, `GATEWAY_CONFIG=configs/development.json`, `REDIS_URL=redis://valkey:6379/1`; port 8080; `extra_hosts: ["host.docker.internal:host-gateway"]`.
  - **`OTEL_EXPORTER_OTLP_ENDPOINT`:** `http://lgtm:4318`, set only in `.env.example` as a commented line.
- Create: `scripts/smoke.sh`, `deploy/grafana/dashboard.json`, `README.md`

**`scripts/smoke.sh`** (needs `GATEWAY_TOKEN`; `GATEWAY_URL` defaults to `http://localhost:8080`):
- `GET /healthz`;
- one `POST /v1/complete`, `feature` `explain`, with a short made-up system and user prompt and `max_tokens` 120;
- `POST /v1/verdicts` with `ok`;
- then the same complete again, expecting `cached: true`.

It prints each status and the answer text, and exits non-zero on any unexpected status.

**`deploy/grafana/dashboard.json`:**
- One dashboard, "LLM gateway", with a `${DS_PROMETHEUS}` datasource input.
- Its seven panels follow spec 7.7, using the Prometheus names from Global Constraints:
  1. refusal rate per target by verdict;
  2. refusal reasons over time;
  3. fallback-rate estimate: 1 − (ok verdicts ÷ requests);
  4. cost per accepted answer;
  5. cache hit rate;
  6. latency p50 and p95 per target;
  7. today's spend against cap, using `increase(gateway_cost_usd_total[1d])`.

**`README.md`:**
- what the gateway is (one paragraph);
- how to run the checks (`scripts/check.sh`) and run it locally, with and without Ollama and with `--profile telemetry`;
- the environment variables;
- the two endpoints with example bodies;
- where the design and plan live.

Nothing about Chess Coach's infrastructure.

- [ ] **Step 1: Write the compose services, smoke script, dashboard and README**
- [ ] **Step 2: Verify the local run with a fake provider**

Run: `scripts/check.sh`, then `docker compose config` (the compose file must parse with both profiles).
Expected: both pass.

With Ollama running on the host (`curl -s localhost:11434/api/tags` answers), also run `docker compose --profile run --profile telemetry up -d` and `scripts/smoke.sh`. Expected: 200, 204 and then `cached: true`, and Grafana at `localhost:3000` lists `gateway_requests_total`. If Ollama is not running, say in the pull request that the owner runs this step. Never install or start Ollama.

- [ ] **Step 3: Pull request** (`docs/run-and-dashboard`; reviewer: Opus 5.5)
