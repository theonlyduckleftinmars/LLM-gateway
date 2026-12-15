// Package provider calls LLM providers over plain net/http. Errors carry a fixed code only.
package provider

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
)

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

// MaxResponseBytes caps how much of a provider response is read.
const MaxResponseBytes = 64 << 10

// Error is a provider failure. Status is the HTTP status received (200 for Truncated or
// BadResponse from a 200 body), or 0 when no response arrived.
type Error struct {
	Code   Code
	Status int
}

func (e *Error) Error() string { return string(e.Code) }

type Adapter interface {
	Call(ctx context.Context, r Request) (Result, error)
}

// New builds the adapter for t.Adapter using c (see NewClient).
func New(t config.Target, c *http.Client) (Adapter, error) {
	base := strings.TrimRight(t.BaseURL, "/")
	switch t.Adapter {
	case "openai":
		return &openAI{t: t, base: base, c: c}, nil
	case "anthropic":
		return &anthropic{t: t, base: base, c: c}, nil
	}
	return nil, errors.New("provider: unknown adapter")
}

// finish applies the shared rules to a parsed 200 body.
func finish(text string, in, out int, usage, truncated, refused bool) (Result, error) {
	res := Result{Text: strings.TrimSpace(text), TokensIn: in, TokensOut: out, UsageKnown: usage}
	switch {
	case truncated:
		return res, &Error{Truncated, 200}
	case refused, res.Text == "":
		return res, &Error{BadResponse, 200}
	}
	return res, nil
}

// checkedUsage distrusts provider counts: they drive charging, so an input count of 0 or less
// or a negative output count means "unknown" and the caller falls back to the estimate.
func checkedUsage(in, out int) (int, int, bool) {
	if in <= 0 || out < 0 {
		return 0, 0, false
	}
	return in, out, true
}
