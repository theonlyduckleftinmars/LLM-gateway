package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
)

func TestCacheRoundTrip(t *testing.T) {
	s, rdb, prefix := newStore(t, nil)
	ctx := context.Background()
	if _, ok, err := s.CacheGet(ctx, "k"); err != nil || ok {
		t.Fatalf("missing: %v, %v", ok, err)
	}
	if err := s.CachePut(ctx, "k", "text", time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := s.CacheGet(ctx, "k"); err != nil || !ok || v != "text" {
		t.Fatalf("got %q, %v, %v", v, ok, err)
	}
	if d := rdb.PTTL(ctx, prefix+"cache:k").Val(); d <= 0 || d > time.Minute {
		t.Fatalf("ttl %v", d)
	}
	if err := s.CacheDelete(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.CacheGet(ctx, "k"); ok {
		t.Fatal("still cached after delete")
	}
}

func TestCacheStoreErrors(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	t.Cleanup(func() { _ = rdb.Close() })
	s := store.New(rdb, "x:", time.Now)
	ctx := context.Background()
	_, _, getErr := s.CacheGet(ctx, "k")
	for name, err := range map[string]error{
		"CacheGet": getErr, "CachePut": s.CachePut(ctx, "k", "t", time.Minute), "CacheDelete": s.CacheDelete(ctx, "k"),
	} {
		if err == nil {
			t.Errorf("%s: no error with the store down", name)
		}
	}
}

func TestCachePutRejectsNonPositiveTTL(t *testing.T) {
	s, rdb, prefix := newStore(t, nil)
	for _, ttl := range []time.Duration{0, -time.Second} {
		if err := s.CachePut(context.Background(), "k", "t", ttl); err == nil {
			t.Fatalf("ttl %v accepted", ttl)
		}
	}
	if rdb.Exists(context.Background(), prefix+"cache:k").Val() != 0 {
		t.Fatal("entry written")
	}
}
