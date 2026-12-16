package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/gateway"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/provider"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/telemetry"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/testutil"
)

const token = "tok-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"

type opts struct {
	handler   http.HandlerFunc // both targets; default answers "Hi."
	deadStore bool
	deadline  time.Duration
	log       io.Writer
	ping      func(context.Context) error
}

type rig struct {
	srv *httptest.Server
	st  *store.Store
}

func newRig(t *testing.T, o opts) *rig {
	t.Helper()
	if o.handler == nil {
		o.handler = func(w http.ResponseWriter, _ *http.Request) { testutil.ChatReply(w, "Hi.", 10, 3) }
	}
	if o.deadline == 0 {
		o.deadline = gateway.Deadline
	}
	if o.log == nil {
		o.log = io.Discard
	}
	cfg := &config.Config{Targets: map[string]config.Target{}, Features: map[string]config.Feature{
		"explain": {ID: "explain", Targets: []string{"a", "b"}, MaxTokensCap: 200, USDPerDay: 1, Verdicts: []string{"move"}},
	}}
	adapters := map[string]provider.Adapter{}
	for _, id := range []string{"a", "b"} {
		tg := config.Target{ID: id, Adapter: "openai", BaseURL: testutil.OpenAIServer(t, o.handler), Model: "m",
			USDPerMTokIn: 100, USDPerMTokOut: 300, USDPerDay: 1, PerMinute: 100, TimeoutMS: 2000}
		cfg.Targets[id] = tg
		ad, err := provider.New(tg, provider.NewClient())
		if err != nil {
			t.Fatal(err)
		}
		adapters[id] = ad
	}
	rdb, prefix := testutil.Redis(t)
	if o.deadStore {
		rdb = redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
		t.Cleanup(func() { _ = rdb.Close() })
	}
	st := store.New(rdb, prefix, time.Now)
	tel, err := telemetry.Setup(context.Background(), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	g, err := gateway.New(cfg, adapters, st, tel, o.deadline)
	if err != nil {
		t.Fatal(err)
	}
	if o.ping == nil {
		o.ping = st.Ping
	}
	srv := httptest.NewServer(NewHandler(g, token, o.ping, slog.New(slog.NewJSONHandler(o.log, nil))))
	t.Cleanup(srv.Close)
	return &rig{srv: srv, st: st}
}

const goodBody = `{"feature":"explain","system":"be brief","user":"hello","max_tokens":100}`

func (r *rig) do(t *testing.T, method, path, auth, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, r.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp, out
}

func (r *rig) post(t *testing.T, path, body string) (*http.Response, map[string]any) {
	t.Helper()
	return r.do(t, "POST", path, "Bearer "+token, body)
}

func code(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func wantErr(t *testing.T, resp *http.Response, m map[string]any, status int, c string) {
	t.Helper()
	if resp.StatusCode != status || code(m) != c || m["success"] != false {
		t.Fatalf("got %d %q %v, want %d %q", resp.StatusCode, code(m), m, status, c)
	}
}

func TestCompleteHappyPath(t *testing.T) {
	r := newRig(t, opts{})
	resp, m := r.post(t, "/v1/complete", goodBody)
	data, _ := m["data"].(map[string]any)
	if resp.StatusCode != 200 || m["success"] != true || data["text"] != "Hi." {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(data["attempt_id"].(string)) {
		t.Fatalf("attempt_id %v", data["attempt_id"])
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(resp.Header.Get("X-Request-Id")) {
		t.Fatalf("X-Request-Id %q", resp.Header.Get("X-Request-Id"))
	}
}

func TestAuth(t *testing.T) {
	r := newRig(t, opts{})
	for _, auth := range []string{"", "Bearer wrong", "Bearer " + token + "x", "bearer " + token, "Bearer  " + token, token} {
		resp, m := r.do(t, "POST", "/v1/complete", auth, goodBody)
		wantErr(t, resp, m, 401, "unauthorized")
		resp, m = r.do(t, "POST", "/v1/verdicts", auth, `{}`)
		wantErr(t, resp, m, 401, "unauthorized")
	}
	if resp, _ := r.do(t, "GET", "/healthz", "", ""); resp.StatusCode != 200 {
		t.Fatalf("healthz %d", resp.StatusCode)
	}
}

func TestBodyRejects(t *testing.T) {
	r := newRig(t, opts{})
	big := `{"feature":"explain","user":"` + strings.Repeat("a", 16384) + `"}`
	cases := []struct {
		name, body string
		status     int
		code       string
	}{
		{"too large", big, 413, "payload_too_large"},
		{"unknown field", `{"feature":"explain","extra":1}`, 400, "bad_request"},
		{"trailing object", goodBody + `{}`, 400, "bad_request"},
		{"trailing garbage", goodBody + ` x`, 400, "bad_request"},
		{"max_tokens string", `{"feature":"explain","system":"s","user":"u","max_tokens":"120"}`, 400, "bad_request"},
		{"max_tokens float", `{"feature":"explain","system":"s","user":"u","max_tokens":1.5}`, 400, "bad_request"},
		{"empty", ``, 400, "bad_request"},
		{"bad utf8", "{\"feature\":\"explain\",\"system\":\"s\",\"user\":\"a\xffb\",\"max_tokens\":10}", 422, "invalid_request"},
		{"validate fails", `{"feature":"nope","system":"s","user":"u","max_tokens":10}`, 422, "invalid_request"},
	}
	for _, c := range cases {
		resp, m := r.post(t, "/v1/complete", c.body)
		if resp.StatusCode == 500 {
			t.Fatalf("%s: 500", c.name)
		}
		t.Run(c.name, func(t *testing.T) { wantErr(t, resp, m, c.status, c.code) })
	}
}

func TestErrorMapping(t *testing.T) {
	t.Run("budget", func(t *testing.T) {
		r := newRig(t, opts{})
		if err := seedSpend(r.st, store.FeatureScope("explain"), 1_000_000); err != nil {
			t.Fatal(err)
		}
		resp, m := r.post(t, "/v1/complete", goodBody)
		wantErr(t, resp, m, 429, "budget_exhausted")
	})
	t.Run("all failed", func(t *testing.T) {
		r := newRig(t, opts{handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }})
		resp, m := r.post(t, "/v1/complete", goodBody)
		wantErr(t, resp, m, 503, "all_failed")
	})
	t.Run("store down", func(t *testing.T) {
		r := newRig(t, opts{deadStore: true})
		resp, m := r.post(t, "/v1/complete", goodBody)
		wantErr(t, resp, m, 503, "store_unavailable")
	})
	t.Run("deadline", func(t *testing.T) {
		r := newRig(t, opts{deadline: 300 * time.Millisecond, handler: func(w http.ResponseWriter, req *http.Request) {
			_, _ = io.Copy(io.Discard, req.Body) // lets the server notice the client hanging up
			<-req.Context().Done()
		}})
		resp, m := r.post(t, "/v1/complete", goodBody)
		wantErr(t, resp, m, 504, "deadline")
	})
}

func TestVerdictEndpoint(t *testing.T) {
	r := newRig(t, opts{})
	attempt := func() string {
		_, m := r.post(t, "/v1/complete", goodBody)
		return m["data"].(map[string]any)["attempt_id"].(string)
	}
	id := attempt()
	body := `{"attempt_id":"` + id + `","verdict":"ok"}`
	resp, _ := r.post(t, "/v1/verdicts", body)
	if resp.StatusCode != 204 {
		t.Fatalf("first verdict %d", resp.StatusCode)
	}
	resp, m := r.post(t, "/v1/verdicts", body)
	wantErr(t, resp, m, 404, "unknown_attempt")
	resp, m = r.post(t, "/v1/verdicts", `{"attempt_id":"`+attempt()+`","verdict":"nonsense"}`)
	wantErr(t, resp, m, 422, "unknown_verdict")
	resp, m = r.post(t, "/v1/verdicts", `{"attempt_id":"xyz","verdict":"ok"}`)
	wantErr(t, resp, m, 422, "invalid_request")
	resp, m = r.post(t, "/v1/verdicts", `{"attempt_id":"`+id+`","verdict":"BAD!"}`)
	wantErr(t, resp, m, 422, "invalid_request")
	resp, m = r.post(t, "/v1/verdicts", `{"attempt_id":"`+id+`"} {}`)
	wantErr(t, resp, m, 400, "bad_request")
}

func TestHealthz(t *testing.T) {
	r := newRig(t, opts{})
	resp, m := r.do(t, "GET", "/healthz", "", "")
	if d, _ := m["data"].(map[string]any); resp.StatusCode != 200 || d["redis"] != "ok" || m["success"] != true {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	r = newRig(t, opts{ping: func(context.Context) error { return errors.New("down") }})
	resp, m = r.do(t, "GET", "/healthz", "", "")
	wantErr(t, resp, m, 503, "store_unavailable")
}

func TestLogsHoldNoText(t *testing.T) {
	var buf bytes.Buffer
	r := newRig(t, opts{log: &buf, handler: func(w http.ResponseWriter, _ *http.Request) {
		testutil.ChatReply(w, "ANSWER-SECRET", 10, 3)
	}})
	body := `{"feature":"explain","system":"SYS-SECRET","user":"USER-SECRET","max_tokens":100}`
	r.post(t, "/v1/complete", body)                                                                           // happy
	r.post(t, "/v1/complete", `{"feature":"nope","system":"SYS-SECRET","user":"USER-SECRET","max_tokens":1}`) // refused
	r.do(t, "POST", "/v1/complete", "Bearer wrong", body)                                                     // 401
	r.do(t, "POST", "/v1/complete", "Bearer "+token+"x", body)
	if buf.Len() == 0 {
		t.Fatal("nothing logged")
	}
	for _, s := range []string{"SYS-SECRET", "USER-SECRET", "ANSWER-SECRET", token} {
		if strings.Contains(buf.String(), s) {
			t.Fatalf("log holds %q", s)
		}
	}
}

func TestUnknownPathAndMethodUseEnvelope(t *testing.T) {
	var buf bytes.Buffer
	r := newRig(t, opts{log: &buf})
	hex16 := regexp.MustCompile(`^[0-9a-f]{16}$`)
	cases := []struct {
		name, method, path, auth string
		status                   int
		code, msg                string
	}{
		{"unknown path", "GET", "/nope", "", 404, "not_found", "That was not found."},
		{"unknown path authed", "POST", "/v1/other", "Bearer " + token, 404, "not_found", "That was not found."},
		{"wrong method complete", "GET", "/v1/complete", "", 405, "method_not_allowed", "That method is not allowed here."},
		{"wrong method verdicts", "PUT", "/v1/verdicts", "Bearer " + token, 405, "method_not_allowed", "That method is not allowed here."},
		{"wrong method healthz", "POST", "/healthz", "", 405, "method_not_allowed", "That method is not allowed here."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp, m := r.do(t, c.method, c.path, c.auth, "")
			wantErr(t, resp, m, c.status, c.code)
			e := m["error"].(map[string]any)
			rid := resp.Header.Get("X-Request-Id")
			if e["message"] != c.msg || !hex16.MatchString(rid) || e["request_id"] != rid {
				t.Fatalf("message %v, request id %q vs %v", e["message"], rid, e["request_id"])
			}
		})
	}
	if !strings.Contains(buf.String(), `"code":"not_found"`) || !strings.Contains(buf.String(), `"code":"method_not_allowed"`) {
		t.Fatalf("no request log lines: %s", buf.String())
	}
}

// seedSpend puts micros on a scope's spend key, under a large cap.
func seedSpend(st *store.Store, scope string, micros int64) error {
	_, _, err := st.Reserve(context.Background(), micros, scope, 1<<40, "seed", 1<<40)
	return err
}
