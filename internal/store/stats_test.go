package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
)

func TestStatsSumTodayAndYesterday(t *testing.T) {
	clock := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	s, rdb, prefix := newStore(t, func() time.Time { return clock })
	ctx := context.Background()
	rec := func() {
		if err := s.RecordCost(ctx, "f", "a", 100); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordOK(ctx, "f", "a"); err != nil {
			t.Fatal(err)
		}
	}
	rec() // 13th: too old once the clock is on the 15th
	clock = clock.AddDate(0, 0, 1)
	rec()
	rec()
	if ttl := rdb.TTL(ctx, prefix+"stats:f:a:2026-12-14").Val(); ttl <= 0 || ttl > store.StatsTTL {
		t.Fatalf("ttl %v", ttl)
	}
	got, err := s.Stats(ctx, "f", []string{"a", "b"})
	if err != nil || got["a"] != (store.Stat{CostMicros: 300, OK: 3}) || got["b"] != (store.Stat{}) {
		t.Fatalf("yesterday+today: %+v %v", got, err)
	}
	clock = clock.AddDate(0, 0, 1) // the 15th: 13th ignored, 14th is yesterday
	rec()
	got, _ = s.Stats(ctx, "f", []string{"a"})
	if got["a"] != (store.Stat{CostMicros: 300, OK: 3}) {
		t.Fatalf("got %+v", got["a"])
	}
	clock = clock.AddDate(0, 0, 1) // the 16th: only the 15th and the 14th's gone
	got, _ = s.Stats(ctx, "f", []string{"a"})
	if got["a"] != (store.Stat{CostMicros: 100, OK: 1}) {
		t.Fatalf("got %+v", got["a"])
	}
}

func TestStatsCorruptField(t *testing.T) {
	s, rdb, prefix := newStore(t, nil)
	rdb.HSet(context.Background(), prefix+"stats:f:a:"+time.Now().UTC().Format("2006-01-02"), "cost", "x")
	if _, err := s.Stats(context.Background(), "f", []string{"a"}); err == nil {
		t.Fatal("want error")
	}
}
