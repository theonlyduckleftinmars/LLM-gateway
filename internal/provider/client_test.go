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
			"oversize":   f.ok(strings.Repeat("a", MaxResponseBytes+1-len(f.ok("")))),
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

func TestBodyAtCapSucceeds(t *testing.T) {
	for _, f := range flavors {
		body := f.ok(strings.Repeat("a", MaxResponseBytes-len(f.ok(""))))
		if len(body) != MaxResponseBytes {
			t.Fatalf("%s: body is %d bytes", f.name, len(body))
		}
		res, err := call(t, f, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) }, context.Background())
		if err != nil || len(res.Text) == 0 {
			t.Fatalf("%s: err=%v", f.name, err)
		}
	}
}

func TestUntrustedUsage(t *testing.T) {
	bodies := map[string]map[string]string{
		"openai": {
			"empty":    `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{}}`,
			"missing":  `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}]}`,
			"negative": `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":-1}}`,
			"negin":    `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":-5,"completion_tokens":2}}`,
		},
		"anthropic": {
			"empty":    `{"content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{}}`,
			"missing":  `{"content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn"}`,
			"negative": `{"content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":-1}}`,
			"negin":    `{"content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":-5,"output_tokens":2}}`,
		},
	}
	for _, f := range flavors {
		for name, body := range bodies[f.name] {
			res, err := call(t, f, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) }, context.Background())
			if err != nil || res.UsageKnown || res.TokensIn != 0 || res.TokensOut != 0 {
				t.Fatalf("%s/%s: res=%+v err=%v", f.name, name, res, err)
			}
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

func TestNewClientTransportBounds(t *testing.T) {
	tr, ok := NewClient().Transport.(*http.Transport)
	if !ok || tr.Proxy != nil || tr.IdleConnTimeout != 90*time.Second || tr.TLSHandshakeTimeout != 5*time.Second {
		t.Fatalf("transport = %+v", NewClient().Transport)
	}
}
