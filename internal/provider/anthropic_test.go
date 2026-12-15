package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
)

func anthropicTarget(url string) config.Target {
	return config.Target{Adapter: "anthropic", BaseURL: url, Model: "claude-haiku-5-5", Key: "k"}
}

func anthropicBody(stop string, texts ...string) string {
	blocks := []any{}
	for _, s := range texts {
		blocks = append(blocks, map[string]any{"type": "text", "text": s})
	}
	b, _ := json.Marshal(map[string]any{
		"content": blocks, "stop_reason": stop,
		"usage": map[string]any{"input_tokens": 7, "output_tokens": 4},
	})
	return string(b)
}

func TestAnthropicRequestBody(t *testing.T) {
	var path, key, ver, ct string
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key, ver, ct = r.URL.Path, r.Header.Get("x-api-key"), r.Header.Get("anthropic-version"), r.Header.Get("content-type")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, anthropicBody("end_turn", "ok"))
	}))
	defer srv.Close()
	temp := 0.5
	if _, err := newAdapter(t, anthropicTarget(srv.URL)).Call(context.Background(), Request{System: "S", User: "U", MaxTokens: 120, Temperature: &temp}); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/messages" || key != "k" || ver != "2026-10-21" || ct != "application/json" {
		t.Fatalf("path=%q key=%q ver=%q ct=%q", path, key, ver, ct)
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(`{"model":"claude-haiku-5-5","system":"S","max_tokens":120,"messages":[{"role":"user","content":"U"}],"thinking":{"type":"disabled"}}`), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("body = %v", got)
	}
}

func TestAnthropicSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"content":[{"type":"thinking","text":"x"},{"type":"text","text":"A."},{"type":"text","text":" B."}],"stop_reason":"end_turn","usage":{"input_tokens":7,"output_tokens":4}}`)
	}))
	defer srv.Close()
	res, err := newAdapter(t, anthropicTarget(srv.URL)).Call(context.Background(), Request{System: "S", User: "U", MaxTokens: 5})
	want := Result{Text: "A. B.", TokensIn: 7, TokensOut: 4, UsageKnown: true}
	if err != nil || res != want {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestAnthropicStops(t *testing.T) {
	for stop, code := range map[string]Code{
		"max_tokens":                    Truncated,
		"model_context_window_exceeded": Truncated,
		"refusal":                       BadResponse,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, anthropicBody(stop, "partial"))
		}))
		res, err := newAdapter(t, anthropicTarget(srv.URL)).Call(context.Background(), Request{System: "S", User: "U", MaxTokens: 5})
		srv.Close()
		var pe *Error
		if !errors.As(err, &pe) || pe.Code != code || pe.Status != 200 {
			t.Fatalf("%s: err=%v", stop, err)
		}
		if res.TokensOut != 4 || !res.UsageKnown {
			t.Fatalf("%s: res=%+v", stop, res)
		}
	}
}
