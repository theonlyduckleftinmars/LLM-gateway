// Command fakeprovider is an OpenAI-compatible stand-in for load tests. It never sees real prompts.
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"
)

func newHandler(delay time.Duration) http.Handler {
	var failing atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		if failing.Load() {
			http.Error(w, "fake failure", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 50, "completion_tokens": 20},
		})
	})
	mux.HandleFunc("POST /control/fail", func(w http.ResponseWriter, _ *http.Request) {
		failing.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /control/recover", func(w http.ResponseWriter, _ *http.Request) {
		failing.Store(false)
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "9000"
	}
	ms, err := strconv.Atoi(os.Getenv("DELAY_MS"))
	if err != nil || ms < 0 {
		ms = 0
	}
	srv := &http.Server{Addr: ":" + port, Handler: newHandler(time.Duration(ms) * time.Millisecond), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
