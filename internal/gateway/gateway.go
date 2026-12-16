package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/provider"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/telemetry"
)

const (
	Deadline          = 10 * time.Second
	RateLimitCooldown = 60 * time.Second
	AuthCooldown      = 10 * time.Minute
	DownCooldown      = 30 * time.Second
	FailWindow        = 60 * time.Second
	FailThreshold     = 3

	writeTimeout = time.Second
	maxTokenSane = 1_000_000 // keeps the int64 cost maths far from overflow
)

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

var (
	ErrBudget         = errors.New("budget_exhausted")
	ErrAllFailed      = errors.New("all_failed")
	ErrDeadline       = errors.New("deadline")
	ErrStore          = errors.New("store_unavailable")
	ErrUnknownAttempt = errors.New("unknown_attempt")
	ErrUnknownVerdict = errors.New("unknown_verdict")
)

type Gateway struct {
	cfg      *config.Config
	adapters map[string]provider.Adapter // by target ID
	st       *store.Store
	tel      *telemetry.Telemetry
	deadline time.Duration
}

// New fails when a dependency is nil or a feature's target has no adapter, so a
// misconfiguration stops startup instead of failing every request.
func New(cfg *config.Config, adapters map[string]provider.Adapter, st *store.Store, tel *telemetry.Telemetry, deadline time.Duration) (*Gateway, error) {
	if cfg == nil || st == nil || tel == nil {
		return nil, errors.New("gateway: config, store and telemetry are required")
	}
	for _, f := range cfg.Features {
		for _, id := range f.Targets {
			if adapters[id] == nil {
				return nil, fmt.Errorf("gateway: target %q has no adapter", id)
			}
		}
	}
	return &Gateway{cfg: cfg, adapters: adapters, st: st, tel: tel, deadline: deadline}, nil
}

// Complete assumes Validate passed.
func (g *Gateway) Complete(ctx context.Context, a Ask) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, g.deadline)
	defer cancel()
	ctx, span := g.tel.Tracer.Start(ctx, "gateway.complete")
	ans, err := g.run(ctx, a)
	outcome := outcomeOf(ans, err)
	span.SetAttributes(attribute.String("feature", a.Feature), attribute.String("outcome", outcome), attribute.Bool("cached", ans.Cached))
	span.End()
	g.tel.Request(ctx, a.Feature, outcome)
	return ans, err
}

func outcomeOf(ans Answer, err error) string {
	if err == nil && ans.Cached {
		return "cache_hit"
	}
	if err == nil {
		return "answered"
	}
	return err.Error() // the sentinel messages are the outcome labels
}

type step int

const (
	failed step = iota
	skipped
	skippedDown
	answered
)

func (g *Gateway) run(ctx context.Context, a Ask) (Answer, error) {
	f := g.cfg.Features[a.Feature]
	key := g.cacheKey(f, a)
	if ans, hit, err := g.cacheHit(ctx, a, key); hit || err != nil {
		return ans, err
	}
	tried, skips, downs := 0, 0, 0
	for _, id := range g.order(ctx, f) {
		if slices.Contains(a.Exclude, id) {
			continue
		}
		if ctx.Err() != nil {
			return Answer{}, ErrDeadline
		}
		tried++
		ans, s, err := g.attempt(ctx, a, g.cfg.Targets[id], key)
		if err != nil {
			return Answer{}, err
		}
		switch s {
		case answered:
			return ans, nil
		case skipped:
			skips++
		case skippedDown:
			skips++
			downs++
		}
	}
	if ctx.Err() != nil {
		return Answer{}, ErrDeadline
	}
	if tried > 0 && skips == tried && downs == 0 {
		return Answer{}, ErrBudget
	}
	return Answer{}, ErrAllFailed
}

// order is the configured order, or the cost-per-ok ranking for an opted-in feature.
// Stats are advisory: an error falls back to the configured order.
func (g *Gateway) order(ctx context.Context, f config.Feature) []string {
	if !f.ByCostPerOK() {
		return f.Targets
	}
	stats, err := g.st.Stats(ctx, f.ID, f.Targets)
	if err != nil {
		slog.Warn("stats_failed", "feature", f.ID)
		return f.Targets
	}
	return rank(f.Targets, stats, MinOK)
}

// storeErr maps a store error: a spent request deadline wins over store_unavailable.
func (g *Gateway) storeErr(ctx context.Context) error {
	if ctx.Err() != nil {
		return ErrDeadline
	}
	return ErrStore
}

// cooldownSkip reports the skip result for a cooling target, or "".
func (g *Gateway) cooldownSkip(ctx context.Context, tg config.Target) (string, error) {
	cooling, err := g.st.Cooling(ctx, tg.ID)
	if err != nil {
		return "", err
	}
	if cooling == "down" {
		return "skipped_down", nil
	}
	if cooling != "" {
		return "skipped_cooldown", nil
	}
	return "", nil
}

// worstCase is the most a call can cost: one input token per byte plus message overhead, and max_tokens out.
func worstCase(a Ask, tg config.Target) int64 {
	return tg.CostMicros(len(a.System)+len(a.User)+64, a.MaxTokens)
}

func (g *Gateway) attempt(ctx context.Context, a Ask, tg config.Target, key string) (Answer, step, error) {
	skip := func(reason string) (Answer, step, error) {
		g.tel.Attempt(ctx, telemetry.AttemptRecord{Feature: a.Feature, Target: tg.ID, Result: reason})
		if reason == "skipped_down" {
			return Answer{}, skippedDown, nil
		}
		return Answer{}, skipped, nil
	}
	reason, err := g.cooldownSkip(ctx, tg)
	if err != nil {
		return Answer{}, failed, g.storeErr(ctx)
	}
	if reason != "" {
		return skip(reason)
	}
	fs, ts := store.FeatureScope(a.Feature), store.TargetScope(tg.ID)
	r, refused, err := g.st.Reserve(ctx, worstCase(a, tg), fs, g.cfg.Features[a.Feature].DayCapMicros(), ts, tg.DayCapMicros())
	if err != nil {
		// the script may have run on the server: a hold could stay until the day ends
		slog.Warn("reserve_unknown", "target", tg.ID, "micros", worstCase(a, tg))
		return Answer{}, failed, g.storeErr(ctx)
	}
	switch refused {
	case "feature":
		return Answer{}, failed, ErrBudget
	case "target":
		return skip("skipped_budget")
	}
	ok, err := g.st.TakeToken(ctx, tg.ID, tg.PerMinute)
	if err != nil || !ok {
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		defer rcancel()
		if serr := g.st.Settle(rctx, r, 0, fs, ts); serr != nil { // refund
			slog.Warn("refund_failed", "target", tg.ID, "micros", r.Micros)
			err = serr
		}
		if err != nil {
			return Answer{}, failed, g.storeErr(ctx)
		}
		return skip("skipped_rate")
	}
	c := g.call(ctx, g.adapters[tg.ID], a, tg)
	// created after the call so the write timeout does not run during a slow provider call
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	booked, serr := g.settle(wctx, a, tg, r, c)
	if booked { // the spend is in Valkey's books, so the metric records it even if a cooldown write failed
		g.tel.Attempt(ctx, telemetry.AttemptRecord{Feature: a.Feature, Target: tg.ID, Result: c.result,
			Seconds: c.seconds, TokensIn: c.tokensIn, TokensOut: c.tokensOut, CostMicros: c.cost})
	}
	if booked {
		defer g.recordCost(ctx, a, tg, c.cost) // after the writes above so a slow stats write cannot starve them
	}
	if serr != nil {
		return Answer{}, failed, g.storeErr(ctx)
	}
	if c.perr != nil {
		return Answer{}, failed, nil
	}
	id, err := newID()
	if err != nil {
		return Answer{}, failed, ErrStore
	}
	rec := store.Attempt{Feature: a.Feature, Target: tg.ID, Provider: tg.Adapter, Model: tg.Model, CacheKey: key}
	if key != "" {
		rec.Text = c.text // kept for a later ok verdict to cache; lives AttemptTTL
	}
	if err := g.st.SaveAttempt(wctx, id, rec); err != nil {
		return Answer{}, failed, g.storeErr(ctx)
	}
	return Answer{Text: c.text, AttemptID: id, Target: tg.ID, Provider: tg.Adapter, Model: tg.Model}, answered, nil
}

// settle replaces the reservation with the actual cost and sets any cooldown.
// booked reports whether the spend was written, even when a later cooldown write failed.
func (g *Gateway) settle(ctx context.Context, a Ask, tg config.Target, r store.Reservation, c callResult) (booked bool, err error) {
	if c.cost > r.Micros {
		slog.Warn("reserve_exceeded", "target", tg.ID, "micros", c.cost)
	}
	if err := g.st.Settle(ctx, r, c.cost, store.FeatureScope(a.Feature), store.TargetScope(tg.ID)); err != nil {
		slog.Warn("charge_failed", "target", tg.ID, "micros", c.cost, "reserved", r.Micros)
		return false, err
	}
	return true, g.after(ctx, tg, c)
}

// recordCost adds the settled cost to the advisory stats under its own write budget; failure is only logged.
func (g *Gateway) recordCost(ctx context.Context, a Ask, tg config.Target, cost int64) {
	if cost <= 0 || !g.cfg.Features[a.Feature].ByCostPerOK() {
		return
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := g.st.RecordCost(sctx, a.Feature, tg.ID, cost); err != nil {
		slog.Warn("stats_failed", "feature", a.Feature, "target", tg.ID)
	}
}

// after clears or sets the target's failure state once the spend is booked.
func (g *Gateway) after(ctx context.Context, tg config.Target, c callResult) error {
	if c.perr == nil {
		return g.st.ClearFails(ctx, tg.ID)
	}
	switch c.perr.Code {
	case provider.RateLimited:
		return g.st.Cool(ctx, tg.ID, RateLimitCooldown, "rate")
	case provider.Auth:
		slog.Warn("provider_auth", "target", tg.ID)
		return g.st.Cool(ctx, tg.ID, AuthCooldown, "auth")
	case provider.Timeout, provider.ServerError, provider.BadResponse:
		if c.aborted {
			return nil
		}
		n, err := g.st.Fail(ctx, tg.ID, FailWindow)
		if err != nil {
			return err
		}
		if n >= FailThreshold {
			return g.st.Cool(ctx, tg.ID, DownCooldown, "down")
		}
	}
	return nil
}

type callResult struct {
	text                string
	perr                *provider.Error
	result              string
	tokensIn, tokensOut int
	cost                int64
	seconds             float64
	aborted             bool // the request context ended during the call: not the target's fault
}

// call runs one provider call under the per-attempt timeout and works out what to charge:
// usage after a 200, the estimate when no response arrived, nothing for an HTTP error status.
func (g *Gateway) call(ctx context.Context, ad provider.Adapter, a Ask, tg config.Target) callResult {
	actx, cancel := context.WithTimeout(ctx, tg.Timeout())
	defer cancel()
	actx, span := g.tel.Tracer.Start(actx, "gateway.attempt")
	start := time.Now()
	res, err := ad.Call(actx, provider.Request{System: a.System, User: a.User, MaxTokens: a.MaxTokens, Temperature: a.Temperature})
	c := callResult{text: res.Text, result: "ok", seconds: time.Since(start).Seconds(), aborted: ctx.Err() != nil}
	status := 200
	if err != nil {
		if !errors.As(err, &c.perr) {
			c.perr = &provider.Error{Code: provider.ServerError} // unknown error: treat as no response
		}
		c.result, status = string(c.perr.Code), c.perr.Status
	}
	if status == 200 || status == 0 {
		c.tokensIn, c.tokensOut = estimate(a)
		if status == 200 && res.UsageKnown {
			c.tokensIn, c.tokensOut = res.TokensIn, res.TokensOut
		}
		c.tokensIn, c.tokensOut = min(c.tokensIn, maxTokenSane), min(c.tokensOut, maxTokenSane)
		c.cost = tg.CostMicros(c.tokensIn, c.tokensOut)
	}
	span.SetAttributes(attribute.String("target", tg.ID), attribute.String("provider", tg.Adapter),
		attribute.String("model", tg.Model), attribute.String("result", c.result), attribute.Int("status", status),
		attribute.Int("tokens_in", c.tokensIn), attribute.Int("tokens_out", c.tokensOut), attribute.Int64("cost", c.cost))
	span.End()
	return c
}

// estimate is deliberately high: Haiku 5.5's tokenizer averages about 2.5 bytes per token.
func estimate(a Ask) (in, out int) { return (len(a.System)+len(a.User))/2 + 1, a.MaxTokens }

func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
