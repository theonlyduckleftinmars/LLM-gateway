// Package gateway validates requests, fails over across a feature's targets, enforces
// budgets and records attempts and verdicts. It never logs or traces prompt or answer text.
package gateway

import (
	"math"
	"slices"
	"unicode/utf8"
)

const (
	maxSystemBytes = 4000
	maxUserBytes   = 8000
)

// ValidationError names the offending field only, never its value.
type ValidationError struct{ Field string }

func (e *ValidationError) Error() string { return "invalid " + e.Field }

func text(s string, max int) bool { return len(s) >= 1 && len(s) <= max && utf8.ValidString(s) }

// Validate checks a request against the global limits and the feature's config.
func (g *Gateway) Validate(a Ask) error {
	f, ok := g.cfg.Features[a.Feature]
	switch {
	case !ok:
		return &ValidationError{"feature"}
	case !text(a.System, maxSystemBytes):
		return &ValidationError{"system"}
	case !text(a.User, maxUserBytes):
		return &ValidationError{"user"}
	case a.MaxTokens < 1 || a.MaxTokens > f.MaxTokensCap:
		return &ValidationError{"max_tokens"}
	case a.Temperature != nil && !(*a.Temperature >= 0 && *a.Temperature <= 1 && !math.IsNaN(*a.Temperature)):
		return &ValidationError{"temperature"}
	}
	for i, id := range a.Exclude {
		// "cache" is a retry marker: it names no target but makes this request skip the cache.
		if (id != cacheTarget && !slices.Contains(f.Targets, id)) || slices.Contains(a.Exclude[:i], id) {
			return &ValidationError{"exclude"}
		}
	}
	return nil
}
