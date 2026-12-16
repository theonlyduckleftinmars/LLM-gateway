package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/testutil"
)

func newStore(t *testing.T, now func() time.Time) (*store.Store, *redis.Client, string) {
	t.Helper()
	rdb, prefix := testutil.Redis(t)
	if now == nil {
		now = time.Now
	}
	return store.New(rdb, prefix, now), rdb, prefix
}

func TestTakeTokenCapacity(t *testing.T) {
	s, _, _ := newStore(t, nil)
	for i, want := range []bool{true, true, true, false} {
		got, err := s.TakeToken(context.Background(), "a", 3)
		if err != nil || got != want {
			t.Fatalf("call %d: got %v, %v; want %v", i, got, err, want)
		}
	}
}

func TestTakeTokenRefills(t *testing.T) {
	s, _, _ := newStore(t, nil)
	ctx := context.Background()
	n := 0
	for i := 0; i < 700; i++ {
		ok, err := s.TakeToken(ctx, "a", 600)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		n++
	}
	if n < 600 || n > 610 {
		t.Fatalf("allowed %d, want 600..610", n)
	}
	time.Sleep(250 * time.Millisecond)
	if ok, err := s.TakeToken(ctx, "a", 600); err != nil || !ok {
		t.Fatalf("after refill: %v, %v", ok, err)
	}
}

func TestTakeTokenPerTarget(t *testing.T) {
	s, _, _ := newStore(t, nil)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		_, _ = s.TakeToken(ctx, "a", 1)
	}
	if ok, err := s.TakeToken(ctx, "a", 1); err != nil || ok {
		t.Fatalf("a: %v, %v", ok, err)
	}
	if ok, err := s.TakeToken(ctx, "b", 1); err != nil || !ok {
		t.Fatalf("b: %v, %v", ok, err)
	}
}

func TestSpendDayRollover(t *testing.T) {
	cur := time.Date(2026, 12, 15, 23, 59, 0, 0, time.UTC)
	s, rdb, prefix := newStore(t, func() time.Time { return cur })
	ctx := context.Background()
	if v, err := s.Spent(ctx, store.TargetScope("haiku")); err != nil || v != 0 {
		t.Fatalf("missing key: %d, %v", v, err)
	}
	if err := s.Charge(ctx, 0, store.TargetScope("haiku")); err != nil {
		t.Fatal(err)
	}
	if err := s.Charge(ctx, 110, store.TargetScope("haiku"), store.FeatureScope("explain")); err != nil {
		t.Fatal(err)
	}
	for _, sc := range []string{store.TargetScope("haiku"), store.FeatureScope("explain")} {
		if v, err := s.Spent(ctx, sc); err != nil || v != 110 {
			t.Fatalf("%s: %d, %v", sc, v, err)
		}
	}
	ttl, err := rdb.PTTL(ctx, prefix+"spend:target:haiku:2026-12-15").Result()
	if err != nil || ttl < 47*time.Hour || ttl > 48*time.Hour {
		t.Fatalf("ttl %v, %v", ttl, err)
	}
	cur = time.Date(2026, 12, 16, 0, 0, 1, 0, time.UTC)
	if v, err := s.Spent(ctx, store.TargetScope("haiku")); err != nil || v != 0 {
		t.Fatalf("next day: %d, %v", v, err)
	}
}

func TestCoolReason(t *testing.T) {
	s, _, _ := newStore(t, nil)
	ctx := context.Background()
	if r, err := s.Cooling(ctx, "a"); err != nil || r != "" {
		t.Fatalf("before: %q, %v", r, err)
	}
	if err := s.Cool(ctx, "a", 150*time.Millisecond, "down"); err != nil {
		t.Fatal(err)
	}
	if r, err := s.Cooling(ctx, "a"); err != nil || r != "down" {
		t.Fatalf("during: %q, %v", r, err)
	}
	time.Sleep(200 * time.Millisecond)
	if r, err := s.Cooling(ctx, "a"); err != nil || r != "" {
		t.Fatalf("after: %q, %v", r, err)
	}
}

func TestFailCounts(t *testing.T) {
	s, rdb, prefix := newStore(t, nil)
	ctx := context.Background()
	var first time.Duration
	for want := int64(1); want <= 3; want++ {
		n, err := s.Fail(ctx, "a", time.Minute)
		if err != nil || n != want {
			t.Fatalf("Fail = %d, %v; want %d", n, err, want)
		}
		ttl := rdb.PTTL(ctx, prefix+"fails:a").Val()
		if ttl <= 0 || ttl > time.Minute {
			t.Fatalf("ttl %v", ttl)
		}
		if want == 1 {
			first = ttl
			time.Sleep(50 * time.Millisecond)
		} else if ttl >= first {
			t.Fatalf("ttl extended: %v >= %v", ttl, first)
		}
	}
	if err := s.ClearFails(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Fail(ctx, "a", time.Minute); err != nil || n != 1 {
		t.Fatalf("after clear: %d, %v", n, err)
	}
}

func TestAttemptTakenOnce(t *testing.T) {
	s, rdb, prefix := newStore(t, nil)
	ctx := context.Background()
	want := store.Attempt{Feature: "f", Target: "t", Provider: "p", Model: "m", CacheKey: "k", Text: "answer", Cached: true}
	if err := s.SaveAttempt(ctx, "abc", want); err != nil {
		t.Fatal(err)
	}
	ttl, err := rdb.PTTL(ctx, prefix+"attempt:abc").Result()
	if err != nil || ttl < 9*time.Minute+59*time.Second || ttl > 10*time.Minute {
		t.Fatalf("ttl %v, %v", ttl, err)
	}
	got, ok, err := s.TakeAttempt(ctx, "abc")
	if err != nil || !ok || got != want {
		t.Fatalf("first: %+v %v %v", got, ok, err)
	}
	got, ok, err = s.TakeAttempt(ctx, "abc")
	if err != nil || ok || got != (store.Attempt{}) {
		t.Fatalf("second: %+v %v %v", got, ok, err)
	}
}

func TestAttemptCorrupt(t *testing.T) {
	s, rdb, prefix := newStore(t, nil)
	ctx := context.Background()
	rdb.Set(ctx, prefix+"attempt:bad", "{not json", time.Minute)
	if _, ok, err := s.TakeAttempt(ctx, "bad"); err == nil || ok {
		t.Fatalf("want error, got ok=%v err=%v", ok, err)
	}
}

func TestStoreDown(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	t.Cleanup(func() { _ = rdb.Close() })
	s := store.New(rdb, "x:", time.Now)
	ctx := context.Background()
	checks := map[string]error{}
	checks["Ping"] = s.Ping(ctx)
	_, checks["TakeToken"] = s.TakeToken(ctx, "a", 1)
	_, checks["Spent"] = s.Spent(ctx, "s")
	checks["Charge"] = s.Charge(ctx, 1, "s")
	_, checks["Cooling"] = s.Cooling(ctx, "a")
	checks["Cool"] = s.Cool(ctx, "a", time.Second, "down")
	_, checks["Fail"] = s.Fail(ctx, "a", time.Second)
	checks["ClearFails"] = s.ClearFails(ctx, "a")
	checks["SaveAttempt"] = s.SaveAttempt(ctx, "i", store.Attempt{})
	_, _, checks["TakeAttempt"] = s.TakeAttempt(ctx, "i")
	for name, err := range checks {
		if err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}
