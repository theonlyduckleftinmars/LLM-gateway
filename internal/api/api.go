// Package api is the HTTP surface: auth, body limits, envelope and error mapping.
// Logs carry request_id, route, status, code and duration only, never text or headers.
package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/gateway"
)

const (
	maxBody     = 16384
	pingTimeout = 200 * time.Millisecond
)

var (
	attemptRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
	verdictRE = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

type server struct {
	g     *gateway.Gateway
	token []byte
	ping  func(context.Context) error
	log   *slog.Logger
}

// NewHandler routes /v1/complete, /v1/verdicts (bearer token) and /healthz (open).
func NewHandler(g *gateway.Gateway, token string, ping func(context.Context) error, log *slog.Logger) http.Handler {
	s := &server{g: g, token: []byte(token), ping: ping, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/complete", s.route("complete", true, s.complete))
	mux.HandleFunc("POST /v1/verdicts", s.route("verdicts", true, s.verdicts))
	mux.HandleFunc("GET /healthz", s.route("healthz", false, s.healthz))
	// Method-less patterns lose to the method ones above, so they catch only a wrong method (405,
	// before auth: no handler runs); "/" catches every unknown path (404).
	notAllowed := func(http.ResponseWriter, *http.Request) reply { return fail("method_not_allowed") }
	for _, path := range []string{"/v1/complete", "/v1/verdicts", "/healthz"} {
		mux.HandleFunc(path, s.route("method_not_allowed", false, notAllowed))
	}
	mux.HandleFunc("/", s.route("not_found", false, func(http.ResponseWriter, *http.Request) reply { return fail("not_found") }))
	return mux
}

func (s *server) route(name string, auth bool, h func(http.ResponseWriter, *http.Request) reply) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start, rid := time.Now(), newRequestID()
		var rep reply
		if auth && !s.authorized(r) {
			rep = fail("unauthorized")
		} else {
			rep = h(w, r)
		}
		write(w, rid, rep)
		s.log.LogAttrs(r.Context(), slog.LevelInfo, "request",
			slog.String("request_id", rid), slog.String("route", name), slog.Int("status", rep.status),
			slog.String("code", rep.code), slog.Int64("duration_ms", time.Since(start).Milliseconds()))
	}
}

func (s *server) authorized(r *http.Request) bool {
	got := []byte(r.Header.Get("Authorization"))
	want := append([]byte("Bearer "), s.token...)
	return subtle.ConstantTimeCompare(got, want) == 1
}

// decode reads a size-limited, valid-UTF-8 body into dst, strictly. It returns an error code, or "".
func decode(w http.ResponseWriter, r *http.Request, dst any) string {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		return "payload_too_large"
	case err != nil:
		return "bad_request"
	case !utf8.Valid(raw): // json.Unmarshal would silently replace bad bytes
		return "invalid_request"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.More() {
		return "bad_request"
	}
	if _, err := dec.Token(); err != io.EOF {
		return "bad_request"
	}
	return ""
}

type completeBody struct {
	Feature     string   `json:"feature"`
	System      string   `json:"system"`
	User        string   `json:"user"`
	MaxTokens   int      `json:"max_tokens"`
	Temperature *float64 `json:"temperature"`
	Exclude     []string `json:"exclude"`
}

func (s *server) complete(w http.ResponseWriter, r *http.Request) reply {
	var b completeBody
	if code := decode(w, r, &b); code != "" {
		s.g.RecordInvalid(r.Context(), "")
		return fail(code)
	}
	a := gateway.Ask{Feature: b.Feature, System: b.System, User: b.User,
		MaxTokens: b.MaxTokens, Temperature: b.Temperature, Exclude: b.Exclude}
	if err := s.g.Validate(a); err != nil {
		s.g.RecordInvalid(r.Context(), b.Feature)
		return fail("invalid_request")
	}
	ans, err := s.g.Complete(r.Context(), a)
	if err != nil {
		return fail(codeOf(err))
	}
	return ok(map[string]any{"text": ans.Text, "attempt_id": ans.AttemptID, "target": ans.Target,
		"provider": ans.Provider, "model": ans.Model, "cached": ans.Cached})
}

func (s *server) verdicts(w http.ResponseWriter, r *http.Request) reply {
	var b struct {
		AttemptID string `json:"attempt_id"`
		Verdict   string `json:"verdict"`
	}
	if code := decode(w, r, &b); code != "" {
		return fail(code)
	}
	if !attemptRE.MatchString(b.AttemptID) || !verdictRE.MatchString(b.Verdict) {
		return fail("invalid_request")
	}
	if err := s.g.Verdict(r.Context(), b.AttemptID, b.Verdict); err != nil {
		return fail(codeOf(err))
	}
	return reply{status: http.StatusNoContent}
}

func (s *server) healthz(_ http.ResponseWriter, r *http.Request) reply {
	ctx, cancel := context.WithTimeout(r.Context(), pingTimeout)
	defer cancel()
	if s.ping(ctx) != nil {
		return fail("store_unavailable")
	}
	return ok(map[string]string{"redis": "ok"})
}
