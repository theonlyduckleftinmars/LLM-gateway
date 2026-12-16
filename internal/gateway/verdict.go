package gateway

import (
	"context"
	"log/slog"
	"regexp"
)

var attemptIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Verdict consumes the attempt record (once) and counts the verdict when the feature allows it.
func (g *Gateway) Verdict(ctx context.Context, attemptID, verdict string) error {
	if !attemptIDRE.MatchString(attemptID) {
		return ErrUnknownAttempt
	}
	// Detached: once GETDEL has consumed the attempt, a caller timeout must not lose the verdict or its cache effect.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	at, found, err := g.st.TakeAttempt(ctx, attemptID)
	if err != nil {
		return ErrStore
	}
	f, fok := g.cfg.Features[at.Feature]
	_, tok := g.cfg.Targets[at.Target]
	tok = tok || at.Target == cacheTarget
	if !found || !fok || !tok {
		return ErrUnknownAttempt
	}
	if err := g.applyCache(ctx, f, at, verdict); err != nil {
		return ErrStore
	}
	if !f.AllowsVerdict(verdict) {
		return ErrUnknownVerdict
	}
	if verdict == "ok" && f.ByCostPerOK() && at.Target != cacheTarget {
		if err := g.st.RecordOK(ctx, f.ID, at.Target); err != nil {
			slog.Warn("stats_failed", "feature", f.ID, "target", at.Target)
		}
	}
	g.tel.Verdict(ctx, f.ID, at.Target, verdict)
	return nil
}

// RecordInvalid counts a rejected request; unconfigured feature names become "unknown".
func (g *Gateway) RecordInvalid(ctx context.Context, feature string) {
	if _, ok := g.cfg.Features[feature]; !ok {
		feature = "unknown"
	}
	g.tel.Request(ctx, feature, "invalid")
}
