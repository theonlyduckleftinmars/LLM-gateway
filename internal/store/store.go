// Package store keeps rate-limit buckets, daily spend, cooldowns and attempt
// records in Valkey. Every error is returned to the caller, who fails closed.
package store

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	AttemptTTL = 10 * time.Minute
	SpendTTL   = 48 * time.Hour
)

func TargetScope(id string) string  { return "target:" + id }
func FeatureScope(id string) string { return "feature:" + id }

type Store struct {
	rdb    *redis.Client
	prefix string
	now    func() time.Time
}

func New(rdb *redis.Client, prefix string, now func() time.Time) *Store {
	return &Store{rdb: rdb, prefix: prefix, now: now}
}

func (s *Store) Ping(ctx context.Context) error { return s.rdb.Ping(ctx).Err() }

func (s *Store) Cooling(ctx context.Context, target string) (bool, error) {
	n, err := s.rdb.Exists(ctx, s.prefix+"cool:"+target).Result()
	return n > 0, err
}

func (s *Store) Cool(ctx context.Context, target string, d time.Duration) error {
	return s.rdb.Set(ctx, s.prefix+"cool:"+target, 1, d).Err()
}
