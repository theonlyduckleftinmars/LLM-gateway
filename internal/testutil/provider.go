package testutil

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// OpenAIServer starts an httptest server whose handler is h, closed on cleanup, and returns its URL.
func OpenAIServer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// ChatReply writes an OpenAI-format 200 with the given text, finish_reason "stop" and usage.
func ChatReply(w http.ResponseWriter, text string, tokensIn, tokensOut int) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": text}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": tokensIn, "completion_tokens": tokensOut},
	})
}
