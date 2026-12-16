package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/provider"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/testutil"
)

// setup describes one test gateway; handlers a and b serve the two targets.
type setup struct {
	a, b      http.HandlerFunc
	deadline  time.Duration
	timeoutMS int
	perMinute int
	deadStore bool
	cacheDays int
	order     string
}

type env struct {
	*Gateway
	st     *store.Store
	rdb    *redis.Client
	prefix string
	cfg    *config.Config
	reader *sdkmetric.ManualReader
	spans  *tracetest.InMemoryExporter
	hitsA  *atomic.Int32
	hitsB  *atomic.Int32
}

func newGateway(t *testing.T, s setup) *env {
	t.Helper()
	e := &env{hitsA: new(atomic.Int32), hitsB: new(atomic.Int32)}
	reply := func(w http.ResponseWriter, _ *http.Request) { testutil.ChatReply(w, "Hi.", 10, 3) }
	count := func(h http.HandlerFunc, n *atomic.Int32) http.HandlerFunc {
		if h == nil {
			h = reply
		}
		return func(w http.ResponseWriter, r *http.Request) { n.Add(1); h(w, r) }
	}
	urlA := testutil.OpenAIServer(t, count(s.a, e.hitsA))
	urlB := testutil.OpenAIServer(t, count(s.b, e.hitsB))
	if s.timeoutMS == 0 {
		s.timeoutMS = 2000
	}
	if s.perMinute == 0 {
		s.perMinute = 100
	}
	mk := func(id, url string) config.Target {
		return config.Target{ID: id, Adapter: "openai", BaseURL: url, Model: "m-" + id,
			USDPerMTokIn: 100, USDPerMTokOut: 300, USDPerDay: 1, PerMinute: s.perMinute, TimeoutMS: s.timeoutMS}
	}
	e.cfg = &config.Config{
		Targets: map[string]config.Target{"a": mk("a", urlA), "b": mk("b", urlB)},
		Features: map[string]config.Feature{
			"explain": {ID: "explain", Targets: []string{"a", "b"}, MaxTokensCap: 200, USDPerDay: 1, Verdicts: []string{"move", "word"}, CacheDays: s.cacheDays, Order: s.order},
		},
	}
	adapters := map[string]provider.Adapter{}
	for id, tg := range e.cfg.Targets {
		ad, err := provider.New(tg, provider.NewClient())
		if err != nil {
			t.Fatal(err)
		}
		adapters[id] = ad
	}
	e.rdb, e.prefix = testutil.Redis(t)
	rc := e.rdb
	if s.deadStore {
		rc = redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
		t.Cleanup(func() { _ = rc.Close() })
	}
	e.st = store.New(rc, e.prefix, time.Now)
	e.reader = sdkmetric.NewManualReader()
	e.spans = tracetest.NewInMemoryExporter()
	tel := newTelemetry(t, e.reader, e.spans)
	if s.deadline == 0 {
		s.deadline = Deadline
	}
	var err error
	if e.Gateway, err = New(e.cfg, adapters, e.st, tel, s.deadline); err != nil {
		t.Fatal(err)
	}
	return e
}

func ask() Ask { return Ask{Feature: "explain", System: "sys", User: "usr", MaxTokens: 100} }

func (e *env) spent(t *testing.T, scope string) int64 {
	t.Helper()
	n, err := e.st.Spent(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *env) estimate() int64 { // ask(): (3+3)/2+1 in, 100 out
	return e.cfg.Targets["a"].CostMicros(4, 100)
}

func TestCompleteFirstTargetAnswers(t *testing.T) {
	e := newGateway(t, setup{})
	ans, err := e.Complete(context.Background(), ask())
	if err != nil {
		t.Fatal(err)
	}
	if ans.Text != "Hi." || ans.Target != "a" || ans.Provider != "openai" || ans.Cached || ans.Model != "m-a" ||
		!regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(ans.AttemptID) {
		t.Fatalf("answer = %+v", ans)
	}
	want := e.cfg.Targets["a"].CostMicros(10, 3)
	if got := e.spent(t, store.TargetScope("a")); got != want {
		t.Fatalf("target spend %d, want %d", got, want)
	}
	if got := e.spent(t, store.FeatureScope("explain")); got != want {
		t.Fatalf("feature spend %d, want %d", got, want)
	}
}

func TestCompleteFailsOver(t *testing.T) {
	status := func(c int) http.HandlerFunc { return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(c) } }
	body := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(s)) }
	}
	cases := []struct {
		name      string
		h         http.HandlerFunc
		timeoutMS int
		cool      time.Duration // minimum PTTL expected, 0 for none
		estimated bool
	}{
		{"500", status(500), 0, 0, false},
		{"429", status(429), 0, 50 * time.Second, false},
		{"401", status(401), 0, 9 * time.Minute, false},
		{"timeout", func(http.ResponseWriter, *http.Request) { time.Sleep(time.Second) }, 200, 0, true},
		{"malformed", body("{not json"), 0, 0, true},
		{"oversized", body(strings.Repeat("x", 70<<10)), 0, 0, true},
		{"redirect", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) }, 0, 0, false},
		{"empty text", func(w http.ResponseWriter, _ *http.Request) { testutil.ChatReply(w, "", 10, 3) }, 0, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newGateway(t, setup{a: c.h, timeoutMS: c.timeoutMS})
			ans, err := e.Complete(context.Background(), ask())
			if err != nil || ans.Target != "b" {
				t.Fatalf("ans=%+v err=%v", ans, err)
			}
			cooling, err := e.st.Cooling(context.Background(), "a")
			if err != nil || (cooling != "") != (c.cool > 0) {
				t.Fatalf("cooling=%q err=%v", cooling, err)
			}
			if c.cool > 0 {
				ttl := e.rdb.PTTL(context.Background(), e.prefix+"cool:a").Val()
				if ttl < c.cool {
					t.Fatalf("pttl %v < %v", ttl, c.cool)
				}
			}
			var want int64
			if c.estimated {
				want = e.estimate()
			}
			if c.name == "empty text" { // usage was reported
				want = e.cfg.Targets["a"].CostMicros(10, 3)
			}
			if got := e.spent(t, store.TargetScope("a")); got != want {
				t.Fatalf("a spend %d, want %d", got, want)
			}
		})
	}
}

func TestCompleteTruncatedFailsOver(t *testing.T) {
	a := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"cut"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":200}}`))
	}
	e := newGateway(t, setup{a: a})
	ans, err := e.Complete(context.Background(), ask())
	if err != nil || ans.Target != "b" {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
	if got, want := e.spent(t, store.TargetScope("a")), e.cfg.Targets["a"].CostMicros(10, 200); got != want {
		t.Fatalf("spend %d, want %d", got, want)
	}
}

func TestCompleteChargesEstimateOnTimeout(t *testing.T) {
	slow := func(http.ResponseWriter, *http.Request) { time.Sleep(time.Second) }
	e := newGateway(t, setup{a: slow, timeoutMS: 200})
	if _, err := e.Complete(context.Background(), ask()); err != nil {
		t.Fatal(err)
	}
	if got := e.spent(t, store.TargetScope("a")); got != e.estimate() {
		t.Fatalf("spend %d, want %d", got, e.estimate())
	}
	if got := e.spent(t, store.FeatureScope("explain")); got < e.estimate() {
		t.Fatalf("feature spend %d", got)
	}
}

func TestCompleteExclude(t *testing.T) {
	e := newGateway(t, setup{})
	a := ask()
	a.Exclude = []string{"a"}
	ans, err := e.Complete(context.Background(), a)
	if err != nil || ans.Target != "b" || e.hitsA.Load() != 0 || e.hitsB.Load() != 1 {
		t.Fatalf("ans=%+v err=%v a=%d b=%d", ans, err, e.hitsA.Load(), e.hitsB.Load())
	}
	a.Exclude = []string{"a", "b"}
	if _, err := e.Complete(context.Background(), a); !errors.Is(err, ErrAllFailed) || e.hitsB.Load() != 1 {
		t.Fatalf("err=%v hitsB=%d", err, e.hitsB.Load())
	}
}

func (e *env) fillErr(scope string, micros int64) error {
	_, _, err := e.st.Reserve(context.Background(), micros, scope, 1<<40, "seed", 1<<40)
	return err
}

func (e *env) fill(t *testing.T, scope string, micros int64) {
	t.Helper()
	if err := e.fillErr(scope, micros); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteFeatureBudgetSpent(t *testing.T) {
	e := newGateway(t, setup{})
	e.fill(t, store.FeatureScope("explain"), e.cfg.Features["explain"].DayCapMicros())
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrBudget) {
		t.Fatalf("err=%v", err)
	}
	if e.hitsA.Load()+e.hitsB.Load() != 0 {
		t.Fatal("provider called")
	}
}

func TestCompleteTargetBudgetSpent(t *testing.T) {
	e := newGateway(t, setup{})
	e.fill(t, store.TargetScope("a"), e.cfg.Targets["a"].DayCapMicros())
	ans, err := e.Complete(context.Background(), ask())
	if err != nil || ans.Target != "b" || e.hitsA.Load() != 0 {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
	e.fill(t, store.TargetScope("b"), e.cfg.Targets["b"].DayCapMicros())
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrBudget) {
		t.Fatalf("err=%v", err)
	}
}

func TestCompleteRateBucketEmpty(t *testing.T) {
	e := newGateway(t, setup{perMinute: 1})
	e.cfg.Features["explain"] = config.Feature{ID: "explain", Targets: []string{"a"}, MaxTokensCap: 200, USDPerDay: 1}
	if _, err := e.Complete(context.Background(), ask()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrBudget) {
		t.Fatalf("err=%v", err)
	}
}

func TestCompleteCoolingTargetSkipped(t *testing.T) {
	e := newGateway(t, setup{})
	if err := e.st.Cool(context.Background(), "a", time.Minute, "rate"); err != nil {
		t.Fatal(err)
	}
	ans, err := e.Complete(context.Background(), ask())
	if err != nil || ans.Target != "b" || e.hitsA.Load() != 0 {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
	if got := attemptCount(t, e, "a", "skipped_cooldown"); got != 1 {
		t.Fatalf("skipped_cooldown = %d", got)
	}
}

func TestCompleteAllFail(t *testing.T) {
	h := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }
	e := newGateway(t, setup{a: h, b: h})
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrAllFailed) {
		t.Fatalf("err=%v", err)
	}
	if got := e.spent(t, store.FeatureScope("explain")); got != 0 {
		t.Fatalf("HTTP errors charged %d", got)
	}
}

func TestCompleteDeadline(t *testing.T) {
	slow := func(w http.ResponseWriter, _ *http.Request) { time.Sleep(time.Second) }
	e := newGateway(t, setup{a: slow, b: slow, deadline: 300 * time.Millisecond, timeoutMS: 250})
	start := time.Now()
	_, err := e.Complete(context.Background(), ask())
	if !errors.Is(err, ErrDeadline) || time.Since(start) > 450*time.Millisecond {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
	if got := e.spent(t, store.TargetScope("a")); got != e.estimate() {
		t.Fatalf("timeout charge lost: %d", got)
	}
}

func TestCompleteStoreDown(t *testing.T) {
	e := newGateway(t, setup{deadStore: true})
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrStore) {
		t.Fatalf("err=%v", err)
	}
	if e.hitsA.Load()+e.hitsB.Load() != 0 {
		t.Fatal("provider called")
	}
}

func TestVerdictOnce(t *testing.T) {
	e := newGateway(t, setup{})
	ans, err := e.Complete(context.Background(), ask())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Verdict(context.Background(), ans.AttemptID, "ok"); err != nil {
		t.Fatal(err)
	}
	if err := e.Verdict(context.Background(), ans.AttemptID, "ok"); !errors.Is(err, ErrUnknownAttempt) {
		t.Fatalf("second: %v", err)
	}
	m := collect(t, e.reader)["gateway.verdicts"]
	if got := sumInt(t, m, map[string]string{"verdict": "ok", "feature": "explain", "target": "a"}); got != 1 {
		t.Fatalf("verdicts = %d", got)
	}
}

func TestVerdictUnknownCode(t *testing.T) {
	e := newGateway(t, setup{})
	ans, _ := e.Complete(context.Background(), ask())
	if err := e.Verdict(context.Background(), ans.AttemptID, "nonsense"); !errors.Is(err, ErrUnknownVerdict) {
		t.Fatalf("err=%v", err)
	}
	if err := e.Verdict(context.Background(), ans.AttemptID, "move"); !errors.Is(err, ErrUnknownAttempt) {
		t.Fatalf("attempt must stay consumed: %v", err)
	}
	if _, ok := collect(t, e.reader)["gateway.verdicts"]; ok {
		t.Fatal("verdict metric recorded for an unknown code")
	}
}

func TestRecordInvalid(t *testing.T) {
	e := newGateway(t, setup{})
	e.RecordInvalid(context.Background(), "explain")
	e.RecordInvalid(context.Background(), "nope")
	m := collect(t, e.reader)["gateway.requests"]
	for _, f := range []string{"explain", "unknown"} {
		if got := sumInt(t, m, map[string]string{"feature": f, "outcome": "invalid"}); got != 1 {
			t.Fatalf("%s = %d", f, got)
		}
	}
}

func TestNoTextInTelemetry(t *testing.T) {
	secrets := []string{"SYS-SECRET", "USER-SECRET", "ANSWER-SECRET"}
	h := func(w http.ResponseWriter, _ *http.Request) { testutil.ChatReply(w, "ANSWER-SECRET", 10, 3) }
	e := newGateway(t, setup{a: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, b: h})
	a := ask()
	a.System, a.User = "SYS-SECRET", "USER-SECRET"
	ans, err := e.Complete(context.Background(), a)
	if err != nil || ans.Text != "ANSWER-SECRET" {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
	_ = e.Verdict(context.Background(), ans.AttemptID, "ok")

	var all []string
	names := map[string]bool{}
	for _, s := range e.spans.GetSpans() {
		names[s.Name] = true
		all = append(all, s.Name)
		all = append(all, attrs(s.Attributes)...)
		for _, ev := range s.Events {
			all = append(all, ev.Name)
			all = append(all, attrs(ev.Attributes)...)
		}
	}
	if !names["gateway.complete"] || !names["gateway.attempt"] {
		t.Fatalf("spans recorded: %v", names)
	}
	has := map[string]bool{}
	for _, s := range e.spans.GetSpans() {
		for _, kv := range s.Attributes {
			has[s.Name+"/"+string(kv.Key)] = true
		}
	}
	for _, k := range []string{"gateway.attempt/tokens_in", "gateway.attempt/tokens_out", "gateway.complete/cached"} {
		if !has[k] {
			t.Fatalf("span attribute %s missing: %v", k, has)
		}
	}
	var rm metricdata.ResourceMetrics
	if err := e.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	if len(rm.ScopeMetrics) == 0 {
		t.Fatal("no metrics recorded")
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			all = append(all, m.Name)
			all = append(all, metricAttrs(m)...)
		}
	}
	for _, s := range all {
		for _, sec := range secrets {
			if strings.Contains(s, sec) {
				t.Fatalf("%q leaked into telemetry: %q", sec, s)
			}
		}
	}
}

func attrs(kvs []attribute.KeyValue) []string {
	var out []string
	for _, kv := range kvs {
		out = append(out, string(kv.Key), kv.Value.String())
	}
	return out
}

func TestNewRejectsMissingAdapter(t *testing.T) {
	e := newGateway(t, setup{})
	tel := newTelemetry(t, sdkmetric.NewManualReader(), tracetest.NewInMemoryExporter())
	ad, _ := provider.New(e.cfg.Targets["a"], provider.NewClient())
	if _, err := New(e.cfg, map[string]provider.Adapter{"a": ad}, e.st, tel, Deadline); err == nil || !strings.Contains(err.Error(), `"b"`) {
		t.Fatalf("missing adapter: %v", err)
	}
	ads := map[string]provider.Adapter{"a": ad, "b": ad}
	for name, fn := range map[string]func() (*Gateway, error){
		"cfg": func() (*Gateway, error) { return New(nil, ads, e.st, tel, Deadline) },
		"st":  func() (*Gateway, error) { return New(e.cfg, ads, nil, tel, Deadline) },
		"tel": func() (*Gateway, error) { return New(e.cfg, ads, e.st, nil, Deadline) },
	} {
		if _, err := fn(); err == nil {
			t.Fatalf("nil %s accepted", name)
		}
	}
	if _, err := New(e.cfg, ads, e.st, tel, Deadline); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteClampsReportedUsage(t *testing.T) {
	h := func(w http.ResponseWriter, _ *http.Request) { testutil.ChatReply(w, "Hi.", 5_000_000, 7_000_000) }
	e := newGateway(t, setup{a: h})
	if _, err := e.Complete(context.Background(), ask()); err != nil {
		t.Fatal(err)
	}
	want := e.cfg.Targets["a"].CostMicros(1_000_000, 1_000_000)
	for _, sc := range []string{store.TargetScope("a"), store.FeatureScope("explain")} {
		if got := e.spent(t, sc); got != want {
			t.Fatalf("%s spend %d, want %d", sc, got, want)
		}
	}
}

func TestSkippedAttemptRecordsNoLatency(t *testing.T) {
	e := newGateway(t, setup{})
	if err := e.st.Cool(context.Background(), "a", time.Minute, "rate"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Complete(context.Background(), ask()); err != nil {
		t.Fatal(err)
	}
	if got := attemptCount(t, e, "a", "skipped_cooldown"); got != 1 {
		t.Fatalf("skipped_cooldown = %d", got)
	}
	for _, dp := range collect(t, e.reader)["gateway.attempt.duration"].Data.(metricdata.Histogram[float64]).DataPoints {
		if v, _ := dp.Attributes.Value("target"); v.AsString() == "a" {
			t.Fatalf("latency recorded for a skipped attempt: %+v", dp)
		}
	}
}

// failCharges makes the post-call spend write (an INCRBY pipeline) fail.
type failCharges struct{ redis.Hook }

func (failCharges) DialHook(next redis.DialHook) redis.DialHook { return next }
func (failCharges) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return next
}
func (failCharges) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, c := range cmds {
			if c.Name() == "incrby" {
				return errors.New("injected")
			}
		}
		return next(ctx, cmds)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestLostChargeIsLogged(t *testing.T) {
	buf := &syncBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	e := newGateway(t, setup{})
	e.rdb.AddHook(failCharges{})
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrStore) {
		t.Fatalf("err=%v", err)
	}
	out := buf.String()
	cost := e.cfg.Targets["a"].CostMicros(10, 3)
	for _, want := range []string{`"msg":"charge_failed"`, `"target":"a"`, fmt.Sprintf(`"micros":%d`, cost), fmt.Sprintf(`"reserved":%d`, worstCase(ask(), e.cfg.Targets["a"]))} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	if strings.Contains(out, "injected") {
		t.Fatalf("error text logged: %s", out)
	}
}

func status(c int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(c) }
}

// onlyA makes target a the feature's sole target.
func (e *env) onlyA() {
	e.cfg.Features["explain"] = config.Feature{ID: "explain", Targets: []string{"a"}, MaxTokensCap: 200, USDPerDay: 1, Verdicts: []string{"move", "word"}}
}

func TestDownAfterThreeFailures(t *testing.T) {
	e := newGateway(t, setup{a: status(500)})
	e.onlyA()
	for i := 1; i <= 4; i++ {
		if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrAllFailed) {
			t.Fatalf("request %d: err=%v", i, err)
		}
	}
	if got := e.hitsA.Load(); got != 3 {
		t.Fatalf("provider hits = %d, want 3", got)
	}
	if got := attemptCount(t, e, "a", "skipped_down"); got != 1 {
		t.Fatalf("skipped_down = %d", got)
	}
}

func TestSuccessClearsFails(t *testing.T) {
	var n atomic.Int32
	e := newGateway(t, setup{a: func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 3 {
			testutil.ChatReply(w, "Hi.", 10, 3)
			return
		}
		w.WriteHeader(500)
	}})
	e.onlyA()
	for i := 1; i <= 6; i++ {
		_, _ = e.Complete(context.Background(), ask())
	}
	if got := e.hitsA.Load(); got != 6 {
		t.Fatalf("provider hits = %d, want 6", got)
	}
}

func TestFailureCodes(t *testing.T) {
	cases := []struct {
		name string
		h    http.HandlerFunc
		ms   int
		down bool
	}{
		{"timeout", func(http.ResponseWriter, *http.Request) { time.Sleep(time.Second) }, 100, true},
		{"server_error", status(500), 0, true},
		{"bad_response", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{not json")) }, 0, true},
		{"client_error", status(400), 0, false},
		{"truncated", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"cut"},"finish_reason":"length"}]}`))
		}, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newGateway(t, setup{a: c.h, timeoutMS: c.ms})
			e.onlyA()
			for i := 0; i < 3; i++ {
				_, _ = e.Complete(context.Background(), ask())
			}
			r, err := e.st.Cooling(context.Background(), "a")
			if err != nil || (r == "down") != c.down {
				t.Fatalf("cooling=%q err=%v, want down=%v", r, err, c.down)
			}
		})
	}
}

func TestRateCooldownStillBudget(t *testing.T) {
	e := newGateway(t, setup{a: status(429)})
	e.onlyA()
	_, _ = e.Complete(context.Background(), ask())
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrBudget) {
		t.Fatalf("err=%v", err)
	}
	if got := attemptCount(t, e, "a", "skipped_cooldown"); got != 1 {
		t.Fatalf("skipped_cooldown = %d", got)
	}
}

func TestAbortedRequestsDoNotCoolTarget(t *testing.T) {
	block := func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}
	t.Run("caller cancels", func(t *testing.T) {
		e := newGateway(t, setup{a: block, timeoutMS: 1000})
		e.onlyA()
		for i := 0; i < 3; i++ {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(100*time.Millisecond, cancel)
			_, _ = e.Complete(ctx, ask())
		}
		if r, err := e.st.Cooling(context.Background(), "a"); err != nil || r != "" {
			t.Fatalf("cooling=%q err=%v", r, err)
		}
		before := e.hitsA.Load()
		_, _ = e.Complete(context.Background(), ask())
		if e.hitsA.Load() != before+1 {
			t.Fatalf("4th request did not reach the provider")
		}
	})
	t.Run("gateway deadline", func(t *testing.T) {
		e := newGateway(t, setup{a: block, timeoutMS: 5000, deadline: 100 * time.Millisecond})
		e.onlyA()
		for i := 0; i < 3; i++ {
			if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrDeadline) {
				t.Fatalf("err=%v", err)
			}
		}
		if r, err := e.st.Cooling(context.Background(), "a"); err != nil || r != "" {
			t.Fatalf("cooling=%q err=%v", r, err)
		}
	})
}

func TestFeatureCapStopsBeforeCall(t *testing.T) {
	e := newGateway(t, setup{})
	wc := worstCase(ask(), e.cfg.Targets["a"])
	e.fill(t, store.FeatureScope("explain"), e.cfg.Features["explain"].DayCapMicros()-wc+1)
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrBudget) {
		t.Fatalf("err=%v", err)
	}
	if e.hitsA.Load()+e.hitsB.Load() != 0 {
		t.Fatal("provider called")
	}
}

func TestSettleChargesActual(t *testing.T) {
	e := newGateway(t, setup{})
	if _, err := e.Complete(context.Background(), ask()); err != nil {
		t.Fatal(err)
	}
	want := e.cfg.Targets["a"].CostMicros(10, 3)
	for _, sc := range []string{store.TargetScope("a"), store.FeatureScope("explain")} {
		if got := e.spent(t, sc); got != want {
			t.Fatalf("%s = %d, want %d", sc, got, want)
		}
	}
}

func TestHTTPErrorRefunds(t *testing.T) {
	e := newGateway(t, setup{a: status(500), b: status(500)})
	_, _ = e.Complete(context.Background(), ask())
	for _, sc := range []string{store.TargetScope("a"), store.TargetScope("b"), store.FeatureScope("explain")} {
		if got := e.spent(t, sc); got != 0 {
			t.Fatalf("%s = %d, want 0", sc, got)
		}
	}
}

func TestRateSkipRefunds(t *testing.T) {
	e := newGateway(t, setup{perMinute: 1})
	e.onlyA()
	if _, err := e.Complete(context.Background(), ask()); err != nil {
		t.Fatal(err)
	}
	a2 := ask()
	a2.User = "other" // avoid any cache
	if _, err := e.Complete(context.Background(), a2); !errors.Is(err, ErrBudget) {
		t.Fatalf("err=%v", err)
	}
	if got := attemptCount(t, e, "a", "skipped_rate"); got != 1 {
		t.Fatalf("skipped_rate = %d", got)
	}
	want := e.cfg.Targets["a"].CostMicros(10, 3)
	for _, sc := range []string{store.TargetScope("a"), store.FeatureScope("explain")} {
		if got := e.spent(t, sc); got != want {
			t.Fatalf("%s = %d, want %d", sc, got, want)
		}
	}
}

func TestSlowCallStillSettles(t *testing.T) {
	slow := func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(writeTimeout + 200*time.Millisecond)
		testutil.ChatReply(w, "Hi.", 10, 3)
	}
	e := newGateway(t, setup{a: slow})
	ans, err := e.Complete(context.Background(), ask())
	if err != nil || ans.Target != "a" {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
	want := e.cfg.Targets["a"].CostMicros(10, 3)
	for _, sc := range []string{store.TargetScope("a"), store.FeatureScope("explain")} {
		if got := e.spent(t, sc); got != want {
			t.Fatalf("%s = %d, want %d", sc, got, want)
		}
	}
	if _, ok, err := e.st.TakeAttempt(context.Background(), ans.AttemptID); err != nil || !ok {
		t.Fatalf("attempt saved: ok=%v err=%v", ok, err)
	}
}

// failOn makes redis commands fail when match reports true for the command's arguments.
type failOn struct {
	redis.Hook
	match func(args string) bool
}

func (failOn) DialHook(next redis.DialHook) redis.DialHook { return next }
func (f failOn) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, c redis.Cmder) error {
		if f.match(fmt.Sprint(c.Args()...)) {
			return errors.New("injected")
		}
		return next(ctx, c)
	}
}
func (f failOn) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, c := range cmds {
			if f.match(fmt.Sprint(c.Args()...)) {
				return errors.New("injected")
			}
		}
		return next(ctx, cmds)
	}
}

func captureLog(t *testing.T) *syncBuf {
	buf := &syncBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func TestRateTokenStoreErrorRefunds(t *testing.T) {
	e := newGateway(t, setup{})
	e.rdb.AddHook(failOn{match: func(a string) bool { return strings.Contains(a, "bucket:") }})
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrStore) {
		t.Fatalf("err=%v", err)
	}
	for _, sc := range []string{store.TargetScope("a"), store.FeatureScope("explain")} {
		if got := e.spent(t, sc); got != 0 {
			t.Fatalf("%s = %d, reservation leaked", sc, got)
		}
	}
	if e.hitsA.Load() != 0 {
		t.Fatal("provider called")
	}
}

func TestRefundFailureIsLogged(t *testing.T) {
	buf := captureLog(t)
	e := newGateway(t, setup{})
	e.rdb.AddHook(failOn{match: func(a string) bool { return strings.Contains(a, "bucket:") || strings.Contains(a, "incrby") }})
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrStore) {
		t.Fatalf("err=%v", err)
	}
	if out := buf.String(); !strings.Contains(out, `"msg":"refund_failed"`) || !strings.Contains(out, `"target":"a"`) || strings.Contains(out, "injected") {
		t.Fatalf("log = %s", out)
	}
}

func TestActualAboveReservationIsBookedAndWarned(t *testing.T) {
	buf := captureLog(t)
	big := func(w http.ResponseWriter, _ *http.Request) { testutil.ChatReply(w, "Hi.", 100000, 3) }
	e := newGateway(t, setup{a: big})
	if _, err := e.Complete(context.Background(), ask()); err != nil {
		t.Fatal(err)
	}
	want := e.cfg.Targets["a"].CostMicros(100000, 3)
	if want <= worstCase(ask(), e.cfg.Targets["a"]) {
		t.Fatal("test setup: actual must exceed the reservation")
	}
	for _, sc := range []string{store.TargetScope("a"), store.FeatureScope("explain")} {
		if got := e.spent(t, sc); got != want {
			t.Fatalf("%s = %d, want %d", sc, got, want)
		}
	}
	if out := buf.String(); !strings.Contains(out, `"msg":"reserve_exceeded"`) || !strings.Contains(out, fmt.Sprintf(`"micros":%d`, want)) {
		t.Fatalf("log = %s", out)
	}
}

func (e *env) seedStats(t *testing.T, target string, cost, ok int64) {
	t.Helper()
	for i := int64(0); i < ok; i++ {
		if err := e.st.RecordOK(context.Background(), "explain", target); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.RecordCost(context.Background(), "explain", target, cost); err != nil {
		t.Fatal(err)
	}
}

func (e *env) stat(t *testing.T, target string) store.Stat {
	t.Helper()
	m, err := e.st.Stats(context.Background(), "explain", []string{target})
	if err != nil {
		t.Fatal(err)
	}
	return m[target]
}

func cheaperB(t *testing.T, s setup) *env {
	e := newGateway(t, s)
	e.seedStats(t, "a", 9000, 20)
	e.seedStats(t, "b", 1000, 20)
	return e
}

func TestCostPerOKOrder(t *testing.T) {
	e := cheaperB(t, setup{order: "cost_per_ok"})
	ans, err := e.Complete(context.Background(), ask())
	if err != nil || ans.Target != "b" {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
	if got := e.stat(t, "b").CostMicros; got <= 1000 {
		t.Fatalf("settled cost not recorded: %d", got)
	}
	plain := cheaperB(t, setup{})
	if ans, err := plain.Complete(context.Background(), ask()); err != nil || ans.Target != "a" {
		t.Fatalf("configured: ans=%+v err=%v", ans, err)
	}
	if plain.stat(t, "a").CostMicros != 9000 {
		t.Fatal("configured-order feature recorded cost")
	}
}

func TestCostPerOKExclude(t *testing.T) {
	e := cheaperB(t, setup{order: "cost_per_ok"})
	a := ask()
	a.Exclude = []string{"b"}
	if ans, err := e.Complete(context.Background(), a); err != nil || ans.Target != "a" {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
}

func TestCacheKeyIgnoresOrder(t *testing.T) {
	e := cheaperB(t, setup{order: "cost_per_ok", cacheDays: 30})
	f := e.cfg.Features["explain"]
	want := CacheKey("explain", []string{"m-a", "m-b"}, "sys", "usr", 100)
	if got := e.cacheKey(f, ask()); got != want {
		t.Fatalf("key %q want %q", got, want)
	}
}

func TestVerdictRecordsOK(t *testing.T) {
	ctx := context.Background()
	e := newGateway(t, setup{order: "cost_per_ok", cacheDays: 30})
	ans, err := e.Complete(ctx, ask())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Verdict(ctx, ans.AttemptID, "move"); err != nil || e.stat(t, "a").OK != 0 {
		t.Fatalf("non-ok verdict: err=%v ok=%d", err, e.stat(t, "a").OK)
	}
	ans, _ = e.Complete(ctx, ask())
	if err := e.Verdict(ctx, ans.AttemptID, "ok"); err != nil || e.stat(t, "a").OK != 1 {
		t.Fatalf("ok verdict: err=%v ok=%d", err, e.stat(t, "a").OK)
	}
	hit := hitCached(t, e)
	if err := e.Verdict(ctx, hit.AttemptID, "ok"); err != nil || e.stat(t, "cache").OK != 0 || e.stat(t, "a").OK != 1 {
		t.Fatalf("cache verdict recorded: err=%v", err)
	}
	p := newGateway(t, setup{})
	ans, _ = p.Complete(ctx, ask())
	if err := p.Verdict(ctx, ans.AttemptID, "ok"); err != nil || p.stat(t, "a").OK != 0 {
		t.Fatalf("configured feature recorded ok: err=%v", err)
	}
}

func TestStatsErrorFallsBack(t *testing.T) {
	e := cheaperB(t, setup{order: "cost_per_ok"})
	day := time.Now().UTC().Format("2006-01-02")
	e.rdb.HSet(context.Background(), e.prefix+"stats:explain:b:"+day, "cost", "not-a-number")
	ans, err := e.Complete(context.Background(), ask())
	if err != nil || ans.Target != "a" {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
}

// stallStats blocks the stats write until its context ends.
func TestStalledStatsWriteDoesNotFailAnswer(t *testing.T) {
	buf := captureLog(t)
	e := cheaperB(t, setup{order: "cost_per_ok"})
	e.rdb.AddHook(stallOn{match: func(a string) bool { return strings.Contains(a, "hincrby") && strings.Contains(a, "cost") }})
	ans, err := e.Complete(context.Background(), ask())
	if err != nil || ans.AttemptID == "" {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
	if out := buf.String(); !strings.Contains(out, `"msg":"stats_failed"`) || strings.Contains(out, "injected") {
		t.Fatalf("log = %s", out)
	}
}

// stallOn blocks matching pipelines until the command context ends, then fails.
type stallOn struct {
	redis.Hook
	match func(args string) bool
}

func (stallOn) DialHook(next redis.DialHook) redis.DialHook          { return next }
func (stallOn) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (s stallOn) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, c := range cmds {
			if s.match(fmt.Sprint(c.Args()...)) {
				<-ctx.Done()
				return errors.New("injected")
			}
		}
		return next(ctx, cmds)
	}
}

func TestClearFailsErrorStillRecordsAttempt(t *testing.T) {
	e := newGateway(t, setup{})
	e.rdb.AddHook(failOn{match: func(a string) bool { return strings.HasPrefix(a, "del") && strings.Contains(a, "fails:") }})
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrStore) {
		t.Fatalf("err=%v", err)
	}
	m := collect(t, e.reader)
	if _, ok := m["gateway.attempts"]; !ok {
		t.Fatal("attempt not recorded")
	}
	if got := attemptCount(t, e, "a", "ok"); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
	if _, ok := m["gateway.cost.usd"]; !ok {
		t.Fatal("cost not recorded")
	}
}

func TestSettleFailureRecordsNoAttempt(t *testing.T) {
	e := newGateway(t, setup{})
	e.rdb.AddHook(failCharges{})
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrStore) {
		t.Fatalf("err=%v", err)
	}
	if _, ok := collect(t, e.reader)["gateway.attempts"]; ok {
		t.Fatal("attempt recorded though the spend was not booked")
	}
}

func TestReserveErrorIsLogged(t *testing.T) {
	buf := captureLog(t)
	e := newGateway(t, setup{})
	e.rdb.AddHook(failOn{match: func(a string) bool { return strings.HasPrefix(a, "eval") }})
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrStore) {
		t.Fatalf("err=%v", err)
	}
	out := buf.String()
	if !strings.Contains(out, `"msg":"reserve_unknown"`) || !strings.Contains(out, `"target":"a"`) || strings.Contains(out, "injected") {
		t.Fatalf("log = %s", out)
	}
}
