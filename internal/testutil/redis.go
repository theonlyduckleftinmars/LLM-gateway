// Package testutil holds helpers used only by tests.
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/redis/go-redis/v9"
)

// Redis returns a client for REDIS_TEST_URL and a unique key prefix "test:<16 hex>:".
// Cleanup deletes only that prefix's keys (never FLUSHDB: packages run in parallel
// against one Valkey) and closes the client.
func Redis(t *testing.T) (*redis.Client, string) {
	t.Helper()
	url := os.Getenv("REDIS_TEST_URL")
	if url == "" {
		t.Fatal("REDIS_TEST_URL is not set")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatalf("REDIS_TEST_URL: %v", err)
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	prefix := "test:" + hex.EncodeToString(b) + ":"
	rdb := redis.NewClient(opts)
	t.Cleanup(func() {
		ctx := context.Background()
		for k := range rdb.Scan(ctx, 0, prefix+"*", 100).Iterator().Vals(ctx) {
			rdb.Del(ctx, k)
		}
		_ = rdb.Close()
	})
	return rdb, prefix
}
