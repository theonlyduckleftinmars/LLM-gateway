package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
)

type flavor struct {
	name   string
	target func(url string) config.Target
	ok     func(text string) string
}

var flavors = []flavor{
	{"openai", func(u string) config.Target { return openaiTarget(u, "k") }, func(s string) string { return openaiBody(s, "stop") }},
	{"anthropic", anthropicTarget, func(s string) string { return anthropicBody("end_turn", s) }},
}

func call(t *testing.T, f flavor, h http.HandlerFunc, ctx context.Context) (Result, error) {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	return newAdapter(t, f.target(srv.URL)).Call(ctx, Request{System: "S", User: "U", MaxTokens: 5})
}

func wantCode(t *testing.T, err error, code Code, status int) {
	t.Helper()
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != code || pe.Status != status {
		t.Fatalf("err=%v, want %s/%d", err, code, status)
	}
}

func TestStatusMapping(t *testing.T) {
	cases := map[int]Code{429: RateLimited, 401: Auth, 403: Auth, 400: ClientError, 404: ClientError, 500: ServerError, 529: ServerError}
	for _, f := range flavors {
		for status, code := range cases {
			_, err := call(t, f, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }, context.Background())
			wantCode(t, err, code, status)
		}
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	for _, f := range flavors {
		var hits atomic.Int32
		second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
		_, err := call(t, f, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, second.URL, http.StatusFound)
		}, context.Background())
		second.Close()
		wantCode(t, err, BadResponse, 302)
		if hits.Load() != 0 {
			t.Fatalf("%s: redirect followed", f.name)
		}
	}
}

func TestBadBodies(t *testing.T) {
	for _, f := range flavors {
		bodies := map[string]string{
			"oversize":   strings.Repeat("a", MaxResponseBytes+1),
			"malformed":  "{not json",
			"whitespace": f.ok("  \n "),
			"nochoices":  "{}",
		}
		for _, body := range bodies {
			_, err := call(t, f, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) }, context.Background())
			wantCode(t, err, BadResponse, 200)
		}
	}
}

func TestTimeout(t *testing.T) {
	for _, f := range flavors {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		_, err := call(t, f, func(w http.ResponseWriter, r *http.Request) { time.Sleep(200 * time.Millisecond) }, ctx)
		cancel()
		wantCode(t, err, Timeout, 0)
	}
}

func TestTransportErrorIsServerError(t *testing.T) {
	for _, f := range flavors {
		_, err := call(t, f, func(w http.ResponseWriter, r *http.Request) {
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
		}, context.Background())
		wantCode(t, err, ServerError, 0)
	}
}

func TestErrorTextHasCodeOnly(t *testing.T) {
	for _, f := range flavors {
		_, err := call(t, f, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, "secret-provider-detail")
		}, context.Background())
		if err == nil || err.Error() != "server_error" || strings.Contains(err.Error(), "secret") {
			t.Fatalf("err=%v", err)
		}
	}
}

func TestNewRejectsUnknownAdapter(t *testing.T) {
	if _, err := New(config.Target{Adapter: "nope"}, NewClient()); err == nil {
		t.Fatal("want error")
	}
}

func TestNewClientHardening(t *testing.T) {
	c := NewClient()
	if c.CheckRedirect == nil || c.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("client not hardened")
	}
}
