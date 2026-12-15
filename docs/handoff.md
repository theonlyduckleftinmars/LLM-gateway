# LLM gateway for Chess Coach: handoff to the new repo

**Status:** early design conversation, Dec 14, 2026. Nothing here is approved yet. The items marked "proposal" are Opus's suggestions, still waiting on the owner.

**Continued (Dec 14, overnight):** `docs/superpowers/specs/2026-12-14-llm-gateway-design.md` answers questions 1 to 5 as proposals, lays out the approaches (recommends a chess-agnostic Go gateway), and lists the owner's decisions in its section 11.

**Where this goes:** the gateway lives in a new repo the owner is creating. Continue the design in a new Claude Code session started in that repo, and point it at this file. Wiring Chess Coach to the gateway is a separate Chess Coach change, and that change is decision D8 (provider, keys and money are the owner's call).

## Why
The gateway is the LLM provider layer for Chess Coach, filling the empty provider slot behind its explanations (D8). The owner also wants to build it properly on the stack they named: Go or FastAPI, Redis token buckets, OpenTelemetry, Prometheus and Grafana, with OpenAI, Anthropic and Ollama as providers. Chess Coach caps LLM explanations at 440 a day today, so the stack is more than the traffic needs. The value is the separation, provider failover, and building it well. (Opus's reading; the owner may correct it.)

## What Chess Coach already has (the gateway must fit this)
All in `backend/app/` of chess-trainer-ai:

**The provider slot**
- `explainer.py`:
  - `Explainer` Protocol: `provider: str`, `model: str`, `explain(prompt: Prompt) -> str`.
  - Errors are raised as `ExplainerError(reason)`, with reason `timeout`, `rate_limited` or `unavailable`.
  - `explain_or_template()` falls back to the template sentence when there is no provider, the provider fails, or the answer fails the check. Fallback reasons are logged as codes, never as text.
- `explanation_prompt.py`: `Prompt(system, user)` is built from engine facts only. No user-typed text ever goes in.

**The answer check**
- `explanation_check.py`: `check(text, facts)` refuses an answer for any of these reasons: size, sentences, paragraph, characters, link, move, square, piece, owner, piece_square, number, word.
- It also refuses the characters `<>` and backticks, plus `*#[]{}|\/_=~^"`.

**Budgets and limits**
- `explanations.py`, with the numbers in `limits.py`:
  - per user per day: `rl:user:{id}:explanations:{day}` = 20;
  - global: `rl:llm:day:{day}` = 440 and `rl:llm:minute` = 240;
  - `LLM_PROVIDER_CALLS = 4`;
  - `LLM_BUSY_SECONDS = 60`.
- A dormant budget class answers "busy".

**Caching and hosting**
- `explanation_cache.py`: stored explanations in the database.
- Hosting: the API and workers run on Railway, with a Redis already there. The web runs on a Cloudflare Worker.

## Chess Coach rules that carry over
- Never put user-typed text into prompts.
- Show output as plain text.
- Chess Coach's own `check` stays the final gate, even if the gateway checks too.
- Fall back to the template on any failure or exhausted budget.
- Never log emails, tokens or personal data.
- Secrets only in environment variables.

## Proposed shape (proposal)
```
Chess Coach backend ── GatewayExplainer (implements Explainer) ── POST /v1/explain
   {feature, user id, prompt, validation spec: FEN + the moves the answer may name}
Gateway (Railway private network only, service token auth)
  1. budgets: user/day, feature/day in dollars, global/minute (Redis token buckets)
  2. cache: same position + same engine facts + prompt version -> stored answer
  3. route by kind of mistake: simple -> claude-haiku-5-5, hard -> claude-opus-5-5
  4. provider call; error, timeout or 429 -> next provider
  5. chess check: every move named is legal and on the allowed list; failure counts
     as a failed answer -> next provider
  6. OpenTelemetry traces + Prometheus metrics -> Grafana
-> text back -> Chess Coach's full check -> shown, or the template
```

**Chess-specific pieces (proposals)**
- An answer that names an illegal or unlisted move counts as a provider failure and triggers failover.
- A "team" means a Chess Coach feature. Today that's explanations; later it could be the Phase 5 coach chat or play modes. Each feature gets a daily dollar budget, alongside the per-user and global buckets.
- A cross-user position cache: positions carry no personal data, and common opening mistakes repeat. This needs a ruling before it is built.
- Dashboards:
  - illegal-move rate per provider and model;
  - check-failure reasons;
  - template fallback rate;
  - cost per explanation;
  - cache hits.

## Open questions, in order
1. **Where Ollama runs.** Options:
   - local only, for development and tests (Opus's pick: free, needs no keys);
   - a Railway service as the last production fallback (CPU only, so slow, and it costs money);
   - the owner's Mac serving production (rejected: the Mac sleeps).
2. **How to build it** (the approaches step is still to come):
   - a Go gateway with its own chess check;
   - FastAPI in Python, reusing python-chess and Chess Coach's check code;
   - a chess-agnostic Go gateway, where Chess Coach validates and asks for a retry.
3. **Hosting for Prometheus and Grafana:** Grafana Cloud free tier or self-hosted. This costs money, so it's the owner's call.
4. **The cross-user position cache ruling.**
5. **Which Chess Coach features beyond explanations** get a budget at launch.

## Next steps
In the new repo's session:
1. Answer question 1.
2. Lay out the build approaches and pick one.
3. Write the design doc.
4. Write the plan, then build.

The Chess Coach side (a `GatewayExplainer` plus D8) comes back to a Chess Coach session once the gateway exists.
