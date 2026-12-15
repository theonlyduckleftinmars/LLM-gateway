# LLM gateway for Chess Coach: design

**Status:** draft by Opus, Dec 14, 2026. It continues `docs/handoff.md`. A fresh reviewer read it as the builder would and checked its claims against Chess Coach's code; its corrections are in.

**The owner's decisions so far** (Dec 14, about 23:27 CST):
- **Approach C, the chess-agnostic Go gateway:** "Your approach sounds good."
- **Claude Haiku 5.5 for explanations, not Cloudflare Workers AI:** "We won't be using Cloudflare's Workers AI for this. I'd rather the Haiku explanation."
- **The GitHub repo stays public for now.**

**The design was approved by the owner on Dec 14, about 23:32 CST.** Section 11 records every decision.

## 1. What this is, and why

A small service that sits between Chess Coach's backend and the LLM providers. Chess Coach sends a finished prompt; the gateway picks a provider, fails over to the next one when a call fails, keeps spending inside hard daily budgets, and reports what happened to Grafana. It fills the empty provider slot behind Chess Coach's explanations (`Explainer` in `backend/app/explainer.py`), and later the coach's hints (D196).

The owner wants it built properly on the stack they named: Go or FastAPI, Redis token buckets, OpenTelemetry, Prometheus and Grafana, with OpenAI, Anthropic and Ollama as providers. Traffic is small (Chess Coach caps explanations at 440 a day), so the value is the separation, failover, cost control and visibility, and building it well. (The handoff's reading of the owner's intent; the owner may correct it.)

## 2. What I found that changes the handoff

Read from `chess-trainer-ai` on Dec 14, 2026 (`main` at d906509) and from provider docs the same night.

1. **D8 had picked Cloudflare Workers AI; the owner now picks Haiku.** On Dec 10 the owner chose **Cloudflare Workers AI on Workers Free** (`docs/implementation-plan.md` D8): no training on prompts, nothing kept, free. D196 made the coach's hints a second user of that provider. On Dec 14 the owner chose **Claude Haiku 5.5** for explanations instead, with no Cloudflare. This changes D8 and D196, so Chess Coach's decision log needs the change in a Chess Coach session.
2. **Opus costs about 40 times Haiku per explanation.** Claude Haiku 5.5 is $0.10 per million input tokens and $0.50 per million output; Opus 5.5 is $4 and $20 (Anthropic's pricing page, read Dec 14). At 500 tokens in and 120 out, Haiku is about $0.0001 an explanation and Opus about $0.0044. At the 440-a-day cap that is about $1.50 a month against about $58 (about $3 against $119 at the Phase 4 design's 1,500-token estimate). A 60-word plain-text answer does not need Opus. **Proposal:** no Opus route. The Claude API has no free tier (minimum $5 of credits).
3. **"Legal and on the allowed list" is just "on the allowed list".** `ALLOWED_MOVES` are the engine's and Maia-2's moves written in SAN from the real board (`explanation_facts.py`), so every one is legal. Checking a named move needs the list, not the position. The gateway never needs the FEN, and D8 ruled that no FEN goes out. **Proposal:** no FEN in any request to the gateway.
4. **Chess Coach already does much of what the handoff puts in the gateway.** `explanations.py` already enforces 20 explanations per user a day (with the message users see), 440 a day and 240 a minute globally, at most 4 provider calls at once per process, and a 60-second busy window after a 429, and stores each user's answers in the database. **Proposal:** the per-user limit stays in Chess Coach, so the gateway never receives a user ID. The gateway owns what only it can see: provider rates, provider allowances, and dollars.
5. **The final check needs data the gateway should not have.** `explanation_check.check(text, facts)` reads `facts.squares` (the piece on each named square before and after the move), which is never sent to any model. Its 12 refusal reasons are mostly about pieces, numbers and words, not moves.
6. **Two adapters cover every provider.** Ollama (`/v1/chat/completions`), OpenAI, Groq and Cloudflare all speak the OpenAI chat-completions format. Anthropic needs its own (the Messages API). Both adapters are needed: Anthropic for production, and the OpenAI-format one for Ollama in development and any later backup provider.
7. **Haiku 5.5 rejects `temperature`.** A non-default value returns a 400. Thinking is on by default and counts against `max_tokens`, so with Chess Coach's 120-token limit an answer can end before any text. The adapter must send `thinking: {"type": "disabled"}` and leave `temperature` out.
8. **The gateway replaces L4's direct adapter.** `docs/phase-4-l4-cloudflare.md` (D198) proposes a Cloudflare adapter inside Chess Coach and still waits for Fable's ruling. With Cloudflare dropped, that adapter is not built. Its bounds, error mapping and "fall back before the budget runs out" rule move here, and Chess Coach's L4 becomes a `GatewayExplainer` (section 8).
9. **Chess Coach's Valkey also holds its background job queue.** Giving a second service its password would widen what a leak of that password allows. **Proposal:** the gateway gets its own small Valkey.
10. **This repo is public on GitHub** (`theonlyduckleftinmars/LLM-gateway`); Chess Coach's is private (D140). The owner keeps it public for now and chose to commit this doc. The code and its production config hold no secrets.

## 3. Goals, non-goals, anti-goals

**Goals**
- One endpoint Chess Coach calls for every LLM feature, with failover across providers in a configured order.
- Hard daily budgets per feature and per provider, so Chess Coach falls back to the template *before* a provider refuses or bills.
- Visibility per provider and model: how often Chess Coach's check accepts the answer, why it refuses, latency, tokens, cost and cache hits.
- Built on the owner's named stack, to a standard the owner is proud of.

**Non-goals**
- Chess rules in the gateway. Prompt building. Per-user limits. Streaming. Tool calling.
- Callers other than Chess Coach at launch (the design does not stop more later).
- Ollama in production.
- Routing by the kind of mistake. Each feature has one ordered list of models; a route per kind can be added later without changing the API.

**Anti-goals** (failures even if everything technically works)
- Prompt text, answer text, user IDs, emails or keys in logs, traces or metrics.
- A surprise bill: any spend beyond the daily caps the owner approved.
- Chess Coach getting worse. A gateway failure must become the template sentence, never an error page or a long wait.
- A second copy of Chess Coach's check that drifts from the first.

## 4. Constraints

- **Hosting:** Railway, under the $15 hard limit (D9). Railway bills $10 per GB of memory and $20 per vCPU a month for what is used. Added running costs are the owner's decision.
- **Redis:** the gateway's own Valkey on Railway's private network, run like Chess Coach's (D49). Not Chess Coach's Valkey (finding 9).
- **Chess Coach rules that carry over:** no user-typed text in prompts; plain-text output; Chess Coach's check is the final gate; the template on any failure or exhausted budget; never log emails, tokens or personal data; secrets only in environment variables.
- **Accounts and keys:** only the owner creates them and pastes them into Railway; nothing passes through a chat.
- **Anthropic:** no free tier; credits are bought ahead (minimum $5). Haiku 5.5 is $0.10 per million input tokens and $0.50 per million output.

## 5. The handoff's open questions, with my proposals

1. **Where Ollama runs: on the owner's Mac, for development only.** It is free and needs no keys. On Railway a CPU-only 8B model needs about 6 to 8 GB of memory, which is $60 to $80 a month at Railway's $10 per GB, far past the $15 limit; even a 3B model is about $25. Production's last fallback is the template, which costs nothing. Tests never call Ollama; they use a fake provider server. Suggested local model: `llama3.2:3b` (about 2 GB), small and fast. Development only checks the plumbing; answer quality is judged on Haiku.
2. **How to build it:** section 6. My pick is C, in Go.
3. **Prometheus and Grafana: Grafana Cloud's free tier.** The gateway pushes traces and metrics over OTLP, so nothing extra runs on Railway. Grafana Cloud stores metrics in its Prometheus-compatible store, and dashboards use PromQL. Self-hosting Prometheus and Grafana on Railway would add two services and a volume, about $3 to $5 a month. Free-tier limits (about 10,000 metric series and 14-day retention, from secondary sources) are far above what this needs; the owner should confirm them on Grafana's pricing page at sign-up.
4. **The cross-user cache: yes, built last, with exact-prompt keys, storing only answers Chess Coach accepted.** By D8's ruling the prompt holds no FEN and nothing naming the user. A cached answer can only be returned for a byte-identical prompt, and anyone sending that prompt already holds everything in it, so the cache reveals nothing new. Approved by the owner (section 7.6).
5. **Features at launch: explanations only.** The coach's hints (D196) become a second feature entry when play modes with the coach are built. That is one config entry, with its own budget and refusal codes.

## 6. Approaches

All three keep Chess Coach's check as the final gate.

**A. Go gateway with its own move check.** Chess Coach sends the prompt and the allowed moves. The gateway refuses an answer that names any move not on the list, then fails over to the next provider.
- Catches illegal or unlisted moves inside one request.
- Answers Chess Coach refuses for any of its other 11 reasons (pieces, owners, numbers, words) still become the template, with no second try.
- Copies one slice of a 336-line rule set into Go. Every `CHECK_VERSION` bump then needs two repos.

**B. FastAPI gateway running Chess Coach's whole check.** Chess Coach sends the full fact sheet, squares included; the gateway imports a copy (or a shared package) of `explanation_check.py`.
- Fails over on every refusal reason inside one request.
- Two copies of the check, or a new shared package across two repos. The gateway becomes a chess service.
- The full fact sheet leaves Chess Coach.
- A Python service idles at about 60 to 80 MB on Railway (an idle Chess Coach worker measured 79 MB on Dec 8), against about 15 to 30 MB for Go.

**C. Chess-agnostic Go gateway; Chess Coach's check drives failover (the owner's pick, Dec 14).** The gateway knows nothing about chess. When Chess Coach's check refuses an answer, Chess Coach tells the gateway (a "verdict") and asks once more with that model excluded.
- Fails over on all 12 refusal reasons, using the one real check.
- No chess code, FEN or fact sheet in the gateway. The coach's hints and later features reuse it with no gateway change.
- The verdicts give per-model acceptance rates and refusal reasons, the numbers that matter most when choosing a provider. They also keep refused answers out of the cache.
- Cost: one extra round trip on Railway's private network when an answer is refused (milliseconds), plus a small retry loop and a verdict call in Chess Coach.

**Why C, and why Go.** C uses Chess Coach's real check for failover instead of a partial copy, and it is the only approach where the check is never duplicated. Once the gateway holds no chess code, nothing is left to reuse from Python. Go then wins on memory (Railway bills memory), a single static binary, and first-class OpenTelemetry and Redis libraries. C works in FastAPI too, if the owner prefers Python.

## 7. The design (approach C)

### 7.1 Where it runs

```
Chess Coach API (Railway)                       LLM gateway (Railway, private network only)
  explain_or_template(facts)
    GatewayExplainer.explain(prompt) ───────────▶ POST /v1/complete
                                                    1. service token, validate
                                                    2. cache (first ask only)
                                                    3. feature's daily budget
                                                    4. each target in order, minus excluded:
                                                         cooling down? rate bucket? daily budget?
                                                         call ──▶ Anthropic | a backup | Ollama (dev)
                                                         error, timeout, 429 → next target
    ◀─── text, attempt_id, target ──────────────    5. answer
    check(text, facts)
    POST /v1/verdicts {attempt_id, ok | reason} ─▶ metrics; cache the accepted answer
    refused? ask once more, exclude=[target]
    refused again, or any error → template
```

The gateway has its own Valkey (keys under `gw:`), never Chess Coach's, which holds its job queue (finding 9). It is configured with `maxmemory-policy noeviction`: the spend keys carry expiries, and an eviction policy that removes expiring keys could silently reset a budget. If memory fills, writes fail and the gateway fails closed.

### 7.2 API

The bodies use Chess Coach's envelope (`success`, `data`, `error {code, message, request_id}`, `meta`). Unknown JSON fields are refused.

**`POST /v1/complete`**

```json
{
  "feature": "explain",
  "system": "You explain one chess mistake ...",
  "user": "side: white\nplayed: Nf3\n...",
  "max_tokens": 120,
  "temperature": 0.2,
  "exclude": []
}
```

- `feature`: one of the configured features.
- `system` and `user`: non-empty, valid UTF-8; at most 4,000 and 8,000 bytes. The whole body is at most 16 KiB.
- `max_tokens`: 1 up to the feature's cap.
- `temperature`: optional, 0 to 1. Dropped for targets that reject it (Haiku 5.5).
- `exclude`: target IDs from this feature's list. A non-empty `exclude` marks a retry, and a retry never reads the cache.

Chess Coach keeps owning the prompt design: the text, `max_tokens`, `temperature` and `PROMPT_VERSION` all stay on its side.

**Responses, and how `GatewayExplainer` maps them to `ExplainerError` reasons:**

| Status | `code` | Chess Coach reason |
| --- | --- | --- |
| 200 | (`data`: `text`, `attempt_id`, `target`, `provider`, `model`, `cached`) | check the answer |
| 429 | `budget_exhausted` (the feature's or every target's budget, rate or cooldown) | `rate_limited`, which starts the 60 s busy window |
| 503 | `all_failed`, or `store_unavailable` (Redis down) | `unavailable` |
| 504 | `deadline` | `timeout` |
| 400, 401, 413, 422 | validation or auth | none: `GatewayExplainer` raises an ordinary exception, which `explain_or_template` already turns into the `provider_error` fallback (a bug, logged as a code). `ExplainerError` accepts only `timeout`, `rate_limited` and `unavailable` |

**`POST /v1/verdicts`**: `{"attempt_id": "...", "verdict": "ok"}`, or a refusal code from the feature's list (for `explain`: `size`, `sentences`, `paragraph`, `characters`, `link`, `move`, `square`, `piece`, `owner`, `piece_square`, `number`, `word`). The list is fixed so metric labels stay bounded.
- 204 when recorded; 404 for an unknown or expired attempt; 422 for an unknown verdict.
- Each attempt takes one verdict.
- Chess Coach sends it with a 1-second timeout and ignores failures (logged as a code).

**`GET /healthz`**: 200 when the process is up; checks Redis with a 200 ms limit.

**Auth:** every `/v1` call carries `Authorization: Bearer <GATEWAY_TOKEN>`, at least 32 random bytes, compared in constant time. A failure gets a plain 401.

### 7.3 One request, step by step

1. Check the token, then validate the body.
2. **Cache** (feature has caching on and `exclude` is empty): key `gw:cache:{sha256(feature, the feature's target models in order, system, user, max_tokens)}`. Changing a model in the config therefore retires that feature's stored answers. A hit returns the stored text with a new `attempt_id` and `cached: true`.
3. **Feature budget:** if today's spend for the feature (UTC day) is at its cap, return 429 now.
4. **Targets in order**, skipping excluded ones. For each target:
   - Skip it, and record why, if it is cooling down, its rate bucket is empty, or its daily budget is spent.
   - Otherwise call it with its own timeout, inside the request's overall deadline.
   - **Charge** the actual cost from the reported token usage to the target's and the feature's daily spend. Without usage, charge a safe estimate: input bytes ÷ 3 plus `max_tokens`.
   - **Success** means HTTP 200, a well-formed body and non-empty text after trimming. Return it.
   - **On a 429,** set a 60-second cooldown for that target. **On a 401 or 403,** set a 10-minute cooldown and log `auth`, so the owner can be told. Then try the next target.
5. **Store the attempt** at `gw:attempt:{id}` for 10 minutes: feature, target, cache key, text and whether it came from the cache. The ID is 128 random bits.
6. **If nothing answered:** 429 if every target was skipped for budget, rate or cooldown; 504 if the deadline passed; otherwise 503.

**A verdict:**
- Counts `gateway_verdicts_total{feature, target, verdict}`.
- `ok` on a fresh answer writes it to the cache for the feature's `cache_days`.
- A refusal of a cached answer deletes that cache entry.
- The attempt key is deleted either way.

**Time limits (proposal):** 6 s per attempt, 10 s for the whole request, 12 s for Chess Coach's client timeout. With one re-ask, a user waits at most about 24 s in the worst case and usually 1 to 3 s.

### 7.4 Providers

A **target** is one provider and model, with its own prices and limits. A **feature** is an ordered list of targets. One JSON file per environment holds both; `GATEWAY_CONFIG` names it. It is committed, holds no secrets, and is validated at startup; any error stops the process.

```json
{
  "features": {
    "explain": {
      "targets": ["haiku"],
      "max_tokens_cap": 200,
      "usd_per_day": 0.10,
      "cache_days": 30,
      "verdicts": ["size", "sentences", "paragraph", "characters", "link", "move",
                   "square", "piece", "owner", "piece_square", "number", "word"]
    }
  },
  "targets": {
    "haiku": {
      "adapter": "anthropic",
      "base_url": "https://api.anthropic.com",
      "key_env": "ANTHROPIC_API_KEY",
      "model": "claude-haiku-5-5",
      "usd_per_mtok_in": 0.10,
      "usd_per_mtok_out": 0.50,
      "usd_per_day": 0.10,
      "per_minute": 50,
      "timeout_ms": 6000
    }
  }
}
```

The shape is a sketch; the builder may rename fields. The numbers are proposals:
- **`haiku` at $0.10 a day:** at most about $3 a month. At $0.0001 to $0.0002 an explanation, that covers about 440 to 900 a day, which matches Chess Coach's 440-a-day cap. The cap is the owner's money call (section 11).
- **`per_minute` at 50:** a placeholder; set it below the Anthropic account's rate-limit tier once the account exists.
- **One target:** with Haiku alone, failover goes from Haiku straight to the template. A second target is one config entry and a key (section 11).
- **Quality:** the D130 gate still applies: 30 sample explanations from Haiku, read by the owner, before the provider stays on.

**Configs:**
- **Production:** only the targets the owner approves.
- **Development:** a local Ollama target (`http://localhost:11434/v1`, `llama3.2:3b`). `http://` and localhost URLs are refused unless `ENVIRONMENT=development`.

**The two adapters:**
- **`openai`** (Ollama, OpenAI, Groq, Cloudflare): `POST {base_url}/chat/completions` with `model`, `messages` (system, user), `max_tokens` and `temperature`. Reads `choices[0].message.content` and `usage`.
- **`anthropic`:** `POST /v1/messages` with `model`, `system`, one user message, `max_tokens` and `thinking: {"type": "disabled"}`, with no `temperature`, and the `x-api-key` and `anthropic-version` headers. Joins the `text` blocks; reads `usage`. Haiku 5.5 rejects `temperature`, and thinking counts against `max_tokens`.

**Both adapters (as L4 proposed):**
- plain `net/http`, no provider SDKs, since each adapter is one POST;
- no redirects, no proxy, the per-target timeout, and the response read through a 64 KiB limit;
- no retries inside an adapter, because the failover loop is the retry;
- provider error bodies are never logged or returned; each result maps to a fixed code: `ok`, `timeout`, `rate_limited`, `server_error`, `client_error`, `auth`, `bad_response`.

**Secrets** come from environment variables: `GATEWAY_TOKEN`, `REDIS_URL`, `ANTHROPIC_API_KEY`, the key of any later backup provider, and the `OTEL_EXPORTER_OTLP_*` variables.
- Every configured target's key must be present and well formed.
- A provider key that no configured target uses is refused, so a stray key fails loudly (as in L4).

### 7.5 Budgets in Redis

| Limit | Key | How |
| --- | --- | --- |
| Per target, per minute | `gw:bucket:{target}` | Token bucket in one Lua script: capacity `per_minute`, refilled continuously. The owner's "Redis token buckets" |
| Per target, per UTC day, dollars at list price | `gw:spend:target:{target}:{day}` | `INCRBY` micro-dollars after each call; checked before; expires after 2 days |
| Per feature, per UTC day, dollars at list price | `gw:spend:feature:{feature}:{day}` | Same |
| Cooldown after a 429 or an auth failure | `gw:cool:{target}` | `SET ... EX 60` or `EX 600` |

- **Free targets count at list price too,** so one rule protects both a free allowance and real money.
- **Shortcut:** spend is checked before a call and charged after it. Calls already running when a cap is reached can pass it by their own cost, a fraction of a cent here. Reserve worst-case cost before each call if callers or prices grow.
- **If Redis is down, the gateway fails closed** (503 `store_unavailable`). No call goes out without a budget check.

### 7.6 Cache (built last; approved by the owner)

- **Key:** sha256 of the feature, its target models in order, the system text, the user text and `max_tokens`. Value: the answer text. Expiry: the feature's `cache_days` (30 proposed; 0 turns it off).
- **Writes:** only an `ok` verdict writes; a refusal deletes.
- **Retries:** a retry never reads the cache. A lost verdict therefore cannot serve the same refused answer twice.
- **Size:** at 440 answers a day of about 600 bytes, 30 days is about 8 MB in Valkey.
- **No Anthropic prompt caching:** the system prompt is far below Haiku 5.5's 512-token minimum.

### 7.7 Observability

- **Traces:** OpenTelemetry Go SDK, exported over OTLP/HTTP. One span per `/v1/complete`, with a child span per attempt.
  - Attributes: feature, target, provider, model, result code, HTTP status, tokens in and out, cost, cached.
  - Never prompt or answer text, never headers, never a full URL.
- **Metrics:** the same SDK and exporter, read in Grafana as Prometheus metrics:
  - `gateway_requests_total{feature, outcome}`, where `outcome` is `answered`, `cache_hit`, `budget_exhausted`, `all_failed`, `deadline` or `invalid`;
  - `gateway_attempts_total{feature, target, result}`, including `skipped_budget`, `skipped_rate` and `skipped_cooldown`;
  - `gateway_attempt_duration_seconds{target}` (histogram);
  - `gateway_tokens_total{target, direction}`;
  - `gateway_cost_usd_total{feature, target}`;
  - `gateway_verdicts_total{feature, target, verdict}`.
- **Logs:** JSON from Go's `log/slog` to stdout (Railway keeps them), codes only.
- **One Grafana dashboard,** covering the handoff's five panels plus two:
  1. **Refusal rate per model,** by reason. The illegal-move rate is the `move` share.
  2. **Check-refusal reasons** over time.
  3. **Template fallback rate,** estimated as requests that did not end in an `ok` verdict. Fallbacks that happen only inside Chess Coach (the per-user limit, the busy window) are not visible here.
  4. **Cost per accepted explanation:** cost ÷ `ok` verdicts.
  5. **Cache hit rate.**
  6. Latency p50 and p95 per target.
  7. Spend today against each cap.
- **Development:** one `grafana/otel-lgtm` container (OTLP receiver, Prometheus, Tempo and Grafana in one) takes the same OTLP stream, so development and production differ only in endpoint and token.

### 7.8 Security

- **Network:** no public Railway domain. The gateway listens on the private network (bind to `::`, because Railway's private network is IPv6). The service token still applies.
- **Validation:** as in 7.2, before any Redis or provider call. Config, and every key, is validated at startup.
- **Outbound calls:** go only to each target's configured `https` base URL (localhost only in development). No redirects, proxies or unbounded reads.
- **What is never logged or traced:** prompt or answer text, user IDs, headers or keys. Provider error text never reaches logs or Chess Coach.
- **Isolation from Chess Coach's Valkey:** a separate Valkey instance, rather than an ACL user on the shared one. An ACL user would mean changing Chess Coach's Valkey setup under a Fable ruling. A separate instance changes nothing in Chess Coach and costs cents a month.
- **CI:** `go vet`, `staticcheck`, `govulncheck`, Gitleaks, and tests with coverage of at least 80%.

### 7.9 What happens when things fail

| What fails | The gateway | What the user sees |
| --- | --- | --- |
| One provider: timeout, 5xx, 429 or a bad body | Tries the next target | An answer from the next target |
| Every target | 503 or 504 | The template |
| Budgets, rates or cooldowns | 429 | The template; Chess Coach waits 60 s |
| The gateway's Valkey | 503, no provider call | The template |
| Chess Coach's Valkey | Not called | A 503 error from Chess Coach, as today: its limit checks raise `LimiterUnavailable` before any provider call (`ratelimit.py:84-88`). Unchanged by the gateway |
| The gateway itself | — | The template (Chess Coach's client times out at 12 s) |
| Grafana Cloud | Telemetry dropped; answers unaffected | Nothing |
| A verdict call | One metric lost, the answer not cached | Nothing |

### 7.10 Testing

- **Unit:**
  - the failover loop against `httptest` fake providers: success, timeout, 429, 401, 5xx, a malformed body, an oversized body, a redirect, empty text;
  - each adapter's request body (Haiku: no `temperature`; thinking disabled);
  - config and secret validation;
  - error-code mapping.
- **Redis:** the token bucket, the daily spend and cooldowns, run against a real Valkey (Docker locally, a service container in CI). The Lua script is not worth faking.
- **API:** auth, every validation refusal, the verdict and cache paths, and that no prompt or answer text appears in logs or spans (captured with an in-memory exporter).
- **Never a live provider in tests.** A smoke script lets the owner check local Ollama and, once keys exist, one real call to each provider.

### 7.11 Cost to run (estimate)

- **The gateway on Railway:** about 15 to 30 MB idle, so roughly $0.15 to $0.30 a month in memory, plus little CPU.
- **The gateway's own Valkey:** a few MB of data; roughly $0.10 to $0.30 a month.
- **Grafana Cloud:** $0 on the free tier.
- **Anthropic (Haiku 5.5):** at most about $3 a month at a $0.10 daily cap. At today's private-app traffic it is likely cents a month. Credits are bought ahead, $5 minimum.

## 8. The Chess Coach side (a later Chess Coach session; part of D8)

Not built here, but the gateway's API is shaped for it:
- **The `Explainer` protocol has to change.** `explain(prompt) -> str` returns only text (`explainer.py:55-59`), but the verdict and re-ask need the `attempt_id` and `target`. The protocol, `explain_or_template` (`explainer.py:66-89`) and `ProviderGate.call` (`explanations.py:83-92`) all change; the Chess Coach session designs the new shape.
- **`GatewayExplainer`:**
  - a sync POST to `/v1/complete` through Chess Coach's no-redirect opener (`outbound.py`), with a 12 s timeout;
  - responses mapped as in 7.2.
- **After `check`:** send the verdict. On a refusal, ask once more with `exclude=[target]`, then fall back to the template.
- **Slots:** a re-ask keeps one of the 4 provider slots (`limits.py`) for up to about 24 s in the worst case. That is fine at today's traffic; the busy answer covers the rest.
- **Settings:**
  - `LLM_PROVIDER` gains `"gateway"`;
  - `GATEWAY_URL` must be a `.railway.internal` host, validated like the Redis host is today;
  - `GATEWAY_TOKEN` is a `SecretStr`.
- **Chess Coach's cache key** hashes `provider` and `model` with the prompt and check versions (`explanation_cache.py:45-60`). With `provider = "gateway"` and `model = "explain"`, a model change in the gateway's config no longer retires stored answers. **Proposal:** keep D146's rule that a model change bumps `PROMPT_VERSION`, now triggered by a change to the `explain` targets in the gateway config. The stored row can still record the target that answered, taken from the response.
- **Chess Coach's limits:** the provisional 440 a day and 240 a minute can stay as a second guard, or be dropped once the gateway's budgets are live.
- **L4 (D198):** its Cloudflare adapter is dropped with Cloudflare. Its rollout steps carry over: the variables, then 30 samples that the owner reads.
- **D8 and D196** are changed by the owner's Dec 14 choice of Haiku; Chess Coach's decision log records that.

## 9. Left to the builder

- **Libraries:** the Redis client (`go-redis` v9 is the obvious one), router (the standard library's `http.ServeMux` is enough) and test helpers.
- **Code:** the package layout, metric bucket boundaries, the Lua script and the Dockerfile.
- **Naming:** field names in the config file and the exact error `message` strings.

## 10. Build order (a sketch for the plan)

1. Skeleton: config loading and validation, `/healthz`, auth, `/v1/complete` with a fake target and the failover loop.
2. Redis budgets and cooldowns.
3. The two adapters, then a smoke test against local Ollama (needs the owner).
4. OpenTelemetry traces and metrics, local `otel-lgtm`, the dashboard.
5. Verdicts.
6. The cache.
7. Railway deploy and Grafana Cloud (needs the owner's accounts and variables).
8. Chess Coach's `GatewayExplainer` (a Chess Coach session).

## 11. For the owner

**Decided by the owner, Dec 14:**
- Approach C, in Go.
- Claude Haiku 5.5 for explanations; no Cloudflare. No Opus route.
- The repo stays public for now.
- L4's hold-or-ship question no longer applies, because Cloudflare is dropped.

- Haiku's daily cap: $0.10 a day, at most about $3 a month.
- No backup behind Haiku at launch: Haiku, then the template. The failover code is still built and tested.
- Grafana Cloud's free tier.
- The cross-user cache: yes, built last (section 7.6).
- **The design is approved** ("Yes the design is solid"). Commit it and push.
- **Roles:** Sonnet writes the code; Fable reviews security-sensitive pull requests; Opus 5.5 reviews all the others. The details are in `CLAUDE.md`.

**Still open:**
- Running the gateway and its own Valkey on Railway, at about $0.30 to $0.60 a month together. This is needed only at build step 7, which waits for the owner anyway.

**Things only the owner can do, when the build reaches them:**
- Install Ollama on the Mac and pull the development model (`ollama pull llama3.2:3b`, about 2 GB). Needed at build step 3.
- Create a Grafana Cloud account and an OTLP token, then add the `OTEL_EXPORTER_OTLP_*` variables to Railway (step 7).
- Create an Anthropic API account, buy credits ($5 minimum) and add `ANTHROPIC_API_KEY` to the gateway's Railway service (step 7).
- The key of any backup provider, if one is chosen.
- Generate `GATEWAY_TOKEN` and add it to both Railway services.
- Add the gateway's own Valkey service on Railway, with its own password (step 7).
