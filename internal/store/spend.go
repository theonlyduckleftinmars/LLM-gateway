package store

import (
	"context"
	"errors"

	"github.com/redis/go-redis/v9"
)

func (s *Store) spendKey(scope string) string {
	return s.prefix + "spend:" + scope + ":" + s.now().UTC().Format("2006-01-02")
}

// Spent returns today's (UTC) micro-dollars for the scope; 0 when absent.
func (s *Store) Spent(ctx context.Context, scope string) (int64, error) {
	v, err := s.rdb.Get(ctx, s.spendKey(scope)).Int64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	return v, err
}

// Charge adds micros to each scope's daily total. Zero micros is a no-op.
func (s *Store) Charge(ctx context.Context, micros int64, scopes ...string) error {
	if micros == 0 || len(scopes) == 0 {
		return nil
	}
	_, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for _, sc := range scopes {
			k := s.spendKey(sc)
			p.IncrBy(ctx, k, micros)
			p.Expire(ctx, k, SpendTTL)
		}
		return nil
	})
	return err
}
