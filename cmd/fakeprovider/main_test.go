package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/provider"
)

func post(t *testing.T, url string) int {
	t.Helper()
	resp, err := http.Post(url, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestReplyParsesWithAdapter(t *testing.T) {
	srv := httptest.NewServer(newHandler(0))
	defer srv.Close()
	a, err := provider.New(config.Target{Adapter: "openai", BaseURL: srv.URL + "/v1", Model: "fake"}, provider.NewClient())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := a.Call(ctx, provider.Request{System: "s", User: "u", MaxTokens: 20})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "ok" || res.TokensIn != 50 || res.TokensOut != 20 {
		t.Fatalf("got %+v", res)
	}
}

func TestFailToggle(t *testing.T) {
	srv := httptest.NewServer(newHandler(0))
	defer srv.Close()
	chat := srv.URL + "/v1/chat/completions"
	if got := post(t, srv.URL+"/control/fail"); got != 204 {
		t.Fatalf("fail control: %d", got)
	}
	if got := post(t, chat); got != 500 {
		t.Fatalf("failing: %d", got)
	}
	if got := post(t, srv.URL+"/control/recover"); got != 204 {
		t.Fatalf("recover control: %d", got)
	}
	if got := post(t, chat); got != 200 {
		t.Fatalf("recovered: %d", got)
	}
}
