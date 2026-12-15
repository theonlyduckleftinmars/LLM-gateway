package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
)

func cached(t *testing.T) (*env, Answer) {
	t.Helper()
	e := newGateway(t, setup{cacheDays: 30})
	ans, err := e.Complete(context.Background(), ask())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Verdict(context.Background(), ans.AttemptID, "ok"); err != nil {
		t.Fatal(err)
	}
	return e, ans
}

// hitCached completes once more and returns the cache-hit answer.
func hitCached(t *testing.T, e *env) Answer {
	t.Helper()
	ans, err := e.Complete(context.Background(), ask())
	if err != nil || !ans.Cached {
		t.Fatalf("want cache hit: %+v, %v", ans, err)
	}
	return ans
}

func TestCacheHitAfterOkVerdict(t *testing.T) {
	e, first := cached(t)
	spent := e.spent(t, store.FeatureScope("explain"))
	second := hitCached(t, e)
	if second.Text != first.Text || second.AttemptID == first.AttemptID || second.Target != "cache" ||
		second.Provider != "" || second.Model != "" {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	if e.hitsA.Load() != 1 || e.spent(t, store.FeatureScope("explain")) != spent {
		t.Fatalf("provider hits %d, spend changed", e.hitsA.Load())
	}
	if got := sumInt(t, collect(t, e.reader)["gateway.requests"], map[string]string{"outcome": "cache_hit"}); got != 1 {
		t.Fatalf("cache_hit outcome = %d", got)
	}
	if err := e.Verdict(context.Background(), second.AttemptID, "ok"); err != nil {
		t.Fatal(err)
	}
	m := collect(t, e.reader)["gateway.verdicts"]
	if got := sumInt(t, m, map[string]string{"target": "cache", "verdict": "ok"}); got != 1 {
		t.Fatalf("cache verdicts = %d", got)
	}
}

func TestNoCacheWithoutVerdict(t *testing.T) {
	e := newGateway(t, setup{cacheDays: 30})
	for i := 0; i < 2; i++ {
		if _, err := e.Complete(context.Background(), ask()); err != nil {
			t.Fatal(err)
		}
	}
	if e.hitsA.Load() != 2 {
		t.Fatalf("hits %d", e.hitsA.Load())
	}
}

func TestRefusedAnswerNotCached(t *testing.T) {
	e := newGateway(t, setup{cacheDays: 30})
	ans, _ := e.Complete(context.Background(), ask())
	if err := e.Verdict(context.Background(), ans.AttemptID, "move"); err != nil {
		t.Fatal(err)
	}
	if a, _ := e.Complete(context.Background(), ask()); a.Cached || e.hitsA.Load() != 2 {
		t.Fatalf("cached=%v hits=%d", a.Cached, e.hitsA.Load())
	}
}

func TestRefusalOfCachedAnswerEvicts(t *testing.T) {
	e, _ := cached(t)
	if err := e.Verdict(context.Background(), hitCached(t, e).AttemptID, "word"); err != nil {
		t.Fatal(err)
	}
	if a, _ := e.Complete(context.Background(), ask()); a.Cached || e.hitsA.Load() != 2 {
		t.Fatalf("cached=%v hits=%d", a.Cached, e.hitsA.Load())
	}
}

func TestRetrySkipsCache(t *testing.T) {
	e, _ := cached(t)
	a := ask()
	a.Exclude = []string{"b"}
	ans, err := e.Complete(context.Background(), a)
	if err != nil || ans.Cached || ans.Target != "a" || e.hitsA.Load() != 2 {
		t.Fatalf("ans=%+v err=%v hits=%d", ans, err, e.hitsA.Load())
	}
}

func TestRetryAfterCachedRefusal(t *testing.T) {
	e, _ := cached(t)
	if err := e.Verdict(context.Background(), hitCached(t, e).AttemptID, "word"); err != nil {
		t.Fatal(err)
	}
	a := ask()
	a.Exclude = []string{"cache"}
	if err := e.Validate(a); err != nil {
		t.Fatal(err)
	}
	if ans, err := e.Complete(context.Background(), a); err != nil || ans.Cached || e.hitsA.Load() != 2 {
		t.Fatalf("ans=%+v err=%v hits=%d", ans, err, e.hitsA.Load())
	}
}

func TestValidateCacheExclude(t *testing.T) {
	e := newGateway(t, setup{})
	a := ask()
	a.Exclude = []string{"cache", "cache"}
	if err := e.Validate(a); err == nil {
		t.Fatal("duplicate cache accepted")
	}
	a.Exclude = []string{"nope"}
	if err := e.Validate(a); err == nil {
		t.Fatal("unknown target accepted")
	}
}

func TestUnknownVerdictEvictsCached(t *testing.T) {
	e, _ := cached(t)
	if err := e.Verdict(context.Background(), hitCached(t, e).AttemptID, "nonsense"); !errors.Is(err, ErrUnknownVerdict) {
		t.Fatalf("err=%v", err)
	}
	if a, _ := e.Complete(context.Background(), ask()); a.Cached || e.hitsA.Load() != 2 {
		t.Fatalf("cached=%v hits=%d", a.Cached, e.hitsA.Load())
	}
}

func TestCacheOffWhenZeroDays(t *testing.T) {
	e := newGateway(t, setup{})
	ans, _ := e.Complete(context.Background(), ask())
	_ = e.Verdict(context.Background(), ans.AttemptID, "ok")
	if a, _ := e.Complete(context.Background(), ask()); a.Cached || e.hitsA.Load() != 2 {
		t.Fatalf("cached=%v hits=%d", a.Cached, e.hitsA.Load())
	}
	if n := len(e.rdb.Keys(context.Background(), e.prefix+"cache:*").Val()); n != 0 {
		t.Fatalf("%d cache keys", n)
	}
}

func TestCacheTTL(t *testing.T) {
	e, _ := cached(t)
	keys := e.rdb.Keys(context.Background(), e.prefix+"cache:*").Val()
	if len(keys) != 1 {
		t.Fatalf("keys %v", keys)
	}
	d := e.rdb.PTTL(context.Background(), keys[0]).Val()
	if d < 30*24*time.Hour-time.Hour || d > 30*24*time.Hour {
		t.Fatalf("ttl %v", d)
	}
}

func TestCacheReadStoreErrorFailsClosed(t *testing.T) {
	e := newGateway(t, setup{cacheDays: 30, deadStore: true})
	if _, err := e.Complete(context.Background(), ask()); !errors.Is(err, ErrStore) || e.hitsA.Load() != 0 {
		t.Fatalf("err=%v hits=%d", err, e.hitsA.Load())
	}
}

// failCacheWrites makes every SET or DEL on a cache key fail.
type failCacheWrites struct{ redis.Hook }

func (failCacheWrites) DialHook(next redis.DialHook) redis.DialHook { return next }
func (failCacheWrites) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (failCacheWrites) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if a := cmd.Args(); len(a) > 1 && (a[0] == "set" || a[0] == "del") && strings.Contains(a[1].(string), ":cache:") {
			return errors.New("injected")
		}
		return next(ctx, cmd)
	}
}

func TestVerdictCacheWriteFailure(t *testing.T) {
	e := newGateway(t, setup{cacheDays: 30})
	ans, _ := e.Complete(context.Background(), ask())
	e.rdb.AddHook(failCacheWrites{})
	if err := e.Verdict(context.Background(), ans.AttemptID, "ok"); !errors.Is(err, ErrStore) {
		t.Fatalf("put: %v", err)
	}
}

func TestVerdictCacheDeleteFailure(t *testing.T) {
	e, _ := cached(t)
	hit := hitCached(t, e)
	e.rdb.AddHook(failCacheWrites{})
	if err := e.Verdict(context.Background(), hit.AttemptID, "word"); !errors.Is(err, ErrStore) {
		t.Fatalf("delete: %v", err)
	}
}

func TestCacheKey(t *testing.T) {
	k := CacheKey("explain", []string{"m"}, "sys", "usr", 100)
	if k != CacheKey("explain", []string{"m"}, "sys", "usr", 100) || len(k) != 64 {
		t.Fatal("unstable key")
	}
	for _, o := range []string{
		CacheKey("explain", []string{"m2"}, "sys", "usr", 100),
		CacheKey("explain", []string{"m"}, "sys", "usr", 101),
		CacheKey("other", []string{"m"}, "sys", "usr", 100),
	} {
		if o == k {
			t.Fatal("key ignores a field")
		}
	}
	if CacheKey("explain", []string{"m"}, "ab", "c", 1) == CacheKey("explain", []string{"m"}, "a", "bc", 1) {
		t.Fatal("fields not delimited")
	}
}

func TestCacheKeyLengthPrefixesEachModel(t *testing.T) {
	if CacheKey("f", []string{"a,b"}, "s", "u", 1) == CacheKey("f", []string{"a", "b"}, "s", "u", 1) {
		t.Fatal("model list is ambiguous")
	}
}

func TestVerdictSurvivesCancelledContext(t *testing.T) {
	e := newGateway(t, setup{cacheDays: 30})
	ans, err := e.Complete(context.Background(), ask())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.Verdict(ctx, ans.AttemptID, "ok"); err != nil {
		t.Fatalf("verdict: %v", err)
	}
	if n := len(e.rdb.Keys(context.Background(), e.prefix+"cache:*").Val()); n != 1 {
		t.Fatalf("%d cache keys after ok verdict", n)
	}
	if err := e.Verdict(context.Background(), ans.AttemptID, "ok"); !errors.Is(err, ErrUnknownAttempt) {
		t.Fatalf("attempt not consumed: %v", err)
	}
	hit := hitCached(t, e)
	if err := e.Verdict(ctx, hit.AttemptID, "word"); err != nil {
		t.Fatalf("evict verdict: %v", err)
	}
	if n := len(e.rdb.Keys(context.Background(), e.prefix+"cache:*").Val()); n != 0 {
		t.Fatalf("%d cache keys after refusal", n)
	}
}

func TestVerdictNeverWritesCacheWhenCacheDaysZero(t *testing.T) {
	e := newGateway(t, setup{})
	rec := store.Attempt{Feature: "explain", Target: "a", CacheKey: "stale", Text: "t"}
	id := "0123456789abcdef0123456789abcdef"
	if err := e.st.SaveAttempt(context.Background(), id, rec); err != nil {
		t.Fatal(err)
	}
	if err := e.Verdict(context.Background(), id, "ok"); err != nil {
		t.Fatal(err)
	}
	if n := len(e.rdb.Keys(context.Background(), e.prefix+"cache:*").Val()); n != 0 {
		t.Fatalf("%d cache keys with cache_days 0", n)
	}
}
