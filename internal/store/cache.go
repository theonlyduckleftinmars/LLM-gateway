package store

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// CacheGet returns the cached answer for key; absent: ("", false, nil).
func (s *Store) CacheGet(ctx context.Context, key string) (string, bool, error) {
	v, err := s.rdb.Get(ctx, s.prefix+"cache:"+key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	return v, err == nil, err
}

// CachePut stores text for ttl; a ttl at or below zero is refused so no entry is ever immortal.
func (s *Store) CachePut(ctx context.Context, key, text string, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("store: cache ttl must be above zero")
	}
	return s.rdb.Set(ctx, s.prefix+"cache:"+key, text, ttl).Err()
}

func (s *Store) CacheDelete(ctx context.Context, key string) error {
	return s.rdb.Del(ctx, s.prefix+"cache:"+key).Err()
}
