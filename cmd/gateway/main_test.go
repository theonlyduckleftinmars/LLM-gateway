package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/testutil"
)

func TestRunRejectsBadEnv(t *testing.T) {
	if err := run(context.Background(), func(string) string { return "" }, io.Discard); err == nil {
		t.Fatal("expected an error")
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "[::]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
}

func TestRunServesHealthz(t *testing.T) {
	if os.Getenv("REDIS_TEST_URL") == "" {
		t.Fatal("REDIS_TEST_URL is not set")
	}
	upstream := testutil.OpenAIServer(t, func(w http.ResponseWriter, _ *http.Request) { testutil.ChatReply(w, "Hi.", 1, 1) })
	cfg := filepath.Join(t.TempDir(), "c.json")
	body := fmt.Sprintf(`{"features":{"explain":{"targets":["t"],"max_tokens_cap":100,"usd_per_day":1}},
"targets":{"t":{"adapter":"openai","base_url":%q,"key_env":"","model":"m","usd_per_mtok_in":0,"usd_per_mtok_out":0,
"usd_per_day":1,"per_minute":60,"timeout_ms":1000}}}`, upstream)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	vars := map[string]string{
		"ENVIRONMENT": "development", "PORT": port, "GATEWAY_CONFIG": cfg,
		"GATEWAY_TOKEN": "tok-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG", "REDIS_URL": os.Getenv("REDIS_TEST_URL"),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, func(k string) string { return vars[k] }, io.Discard) }()

	var status int
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		resp, err := http.Get("http://127.0.0.1:" + port + "/healthz")
		if err == nil {
			status = resp.StatusCode
			resp.Body.Close()
			break
		}
	}
	if status != 200 {
		t.Fatalf("healthz status %d", status)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return")
	}
}

type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestRunStartupErrorsAreReadableAndSecretFree(t *testing.T) {
	const badToken = "SECRET-TOKEN-VALUE"
	const keyValue = "sk-secret-key-value"
	good := map[string]string{
		"ENVIRONMENT": "development", "GATEWAY_TOKEN": "tok-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG",
		"REDIS_URL": "redis://localhost:6379/0", "GATEWAY_CONFIG": filepath.Join(t.TempDir(), "missing.json"),
		"ANTHROPIC_API_KEY": keyValue,
	}
	run1 := func(m map[string]string) error {
		return run(context.Background(), func(k string) string { return m[k] }, io.Discard)
	}
	bad := map[string]string{}
	for k, v := range good {
		bad[k] = v
	}
	bad["GATEWAY_TOKEN"] = badToken
	err := run1(bad)
	if err == nil || !strings.HasPrefix(err.Error(), "invalid_environment: ") || !strings.Contains(err.Error(), "GATEWAY_TOKEN") ||
		strings.Contains(err.Error(), badToken) {
		t.Fatalf("env error: %v", err)
	}
	err = run1(good)
	if err == nil || !strings.HasPrefix(err.Error(), "invalid_config: ") || strings.Contains(err.Error(), keyValue) ||
		strings.Contains(err.Error(), good["GATEWAY_TOKEN"]) {
		t.Fatalf("config error: %v", err)
	}
}

func TestConnectEnablesContextTimeout(t *testing.T) {
	rdb, err := connect(context.Background(), os.Getenv("REDIS_TEST_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	if !rdb.Options().ContextTimeoutEnabled {
		t.Fatal("ContextTimeoutEnabled is off")
	}
}

func TestShutdownGrace(t *testing.T) {
	if shutdownGrace != 12*time.Second {
		t.Fatalf("shutdownGrace = %v", shutdownGrace)
	}
}

func TestRunLogsJSONStartupLines(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	upstream := testutil.OpenAIServer(t, func(w http.ResponseWriter, _ *http.Request) { testutil.ChatReply(w, "Hi.", 1, 1) })
	cfg := filepath.Join(t.TempDir(), "c.json")
	body := fmt.Sprintf(`{"features":{"explain":{"targets":["t"],"max_tokens_cap":100,"usd_per_day":1}},
"targets":{"t":{"adapter":"openai","base_url":%q,"key_env":"","model":"m","usd_per_mtok_in":0,"usd_per_mtok_out":0,
"usd_per_day":1,"per_minute":60,"timeout_ms":1000}}}`, upstream)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	vars := map[string]string{
		"ENVIRONMENT": "development", "PORT": port, "GATEWAY_CONFIG": cfg,
		"GATEWAY_TOKEN": "tok-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG", "REDIS_URL": os.Getenv("REDIS_TEST_URL"),
	}
	out := &lockedBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, func(k string) string { return vars[k] }, out) }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !strings.Contains(out.String(), "listening"); time.Sleep(50 * time.Millisecond) {
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	slog.Warn("probe_line")
	got := out.String()
	for _, want := range []string{`"msg":"listening"`, `"port":"` + port + `"`, `"msg":"telemetry_off"`, `"msg":"probe_line"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
}
