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

func openaiTarget(url, key string) config.Target {
	return config.Target{Adapter: "openai", BaseURL: url, Model: "m", Key: key}
}

func openaiBody(content, finish string) string {
	b, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": content}, "finish_reason": finish}},
		"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 3},
	})
	return string(b)
}

func newAdapter(t *testing.T, tg config.Target) Adapter {
	t.Helper()
	a, err := New(tg, NewClient())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestOpenAIRequestBody(t *testing.T) {
	var path, auth string
	var got map[string]any
	var hasAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_, hasAuth = r.Header["Authorization"]
		b, _ := io.ReadAll(r.Body)
		got = nil
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, openaiBody("ok", "stop"))
	}))
	defer srv.Close()
	temp := 0.2
	req := Request{System: "S", User: "U", MaxTokens: 120, Temperature: &temp}

	if _, err := newAdapter(t, openaiTarget(srv.URL, "k")).Call(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if path != "/chat/completions" || auth != "Bearer k" {
		t.Fatalf("path=%q auth=%q", path, auth)
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(`{"model":"m","messages":[{"role":"system","content":"S"},{"role":"user","content":"U"}],"max_tokens":120,"temperature":0.2}`), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("body = %v", got)
	}

	if _, err := newAdapter(t, openaiTarget(srv.URL, "")).Call(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if hasAuth {
		t.Fatal("Authorization sent with empty key")
	}
}

func TestOpenAIOmitsTemperatureWhenNil(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, openaiBody("ok", "stop"))
	}))
	defer srv.Close()
	if _, err := newAdapter(t, openaiTarget(srv.URL, "k")).Call(context.Background(), Request{System: "S", User: "U", MaxTokens: 5}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["temperature"]; ok {
		t.Fatal("temperature present")
	}
}

func TestOpenAISuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, openaiBody("  Hi.  ", "stop"))
	}))
	defer srv.Close()
	res, err := newAdapter(t, openaiTarget(srv.URL, "k")).Call(context.Background(), Request{System: "S", User: "U", MaxTokens: 5})
	want := Result{Text: "Hi.", TokensIn: 10, TokensOut: 3, UsageKnown: true}
	if err != nil || res != want {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestOpenAITruncated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, openaiBody("cut", "length"))
	}))
	defer srv.Close()
	res, err := newAdapter(t, openaiTarget(srv.URL, "k")).Call(context.Background(), Request{System: "S", User: "U", MaxTokens: 5})
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != Truncated || pe.Status != 200 {
		t.Fatalf("err=%v", err)
	}
	if res.TokensOut != 3 || !res.UsageKnown {
		t.Fatalf("res=%+v", res)
	}
}
