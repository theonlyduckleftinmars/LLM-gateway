// Package store keeps rate-limit buckets, daily spend, cooldowns and attempt
// records in Valkey. Every error is returned to the caller, who fails closed.
package store

import (
	"context"
	"errors"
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

// Cooling returns the cooldown reason ("rate", "auth" or "down"), or "" when not cooling.
func (s *Store) Cooling(ctx context.Context, target string) (string, error) {
	r, err := s.rdb.Get(ctx, s.prefix+"cool:"+target).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return r, err
}

func (s *Store) Cool(ctx context.Context, target string, d time.Duration, reason string) error {
	return s.rdb.Set(ctx, s.prefix+"cool:"+target, reason, d).Err()
}

// Fail counts a failure; the window starts at the first failure and is not extended.
func (s *Store) Fail(ctx context.Context, target string, window time.Duration) (int64, error) {
	key := s.prefix + "fails:" + target
	var incr *redis.IntCmd
	_, err := s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		incr = p.Incr(ctx, key)
		p.ExpireNX(ctx, key, window)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return incr.Val(), nil
}

func (s *Store) ClearFails(ctx context.Context, target string) error {
	return s.rdb.Del(ctx, s.prefix+"fails:"+target).Err()
}
