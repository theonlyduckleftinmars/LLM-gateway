package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/redis/go-redis/v9"
)

type Attempt struct {
	Feature, Target, Provider, Model, CacheKey, Text string
	Cached                                           bool
}

func (s *Store) SaveAttempt(ctx context.Context, id string, a Attempt) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return s.rdb.Set(ctx, s.prefix+"attempt:"+id, b, AttemptTTL).Err()
}

// TakeAttempt reads and deletes the record atomically (GETDEL), so a verdict
// can be accepted once. Absent: (zero, false, nil).
func (s *Store) TakeAttempt(ctx context.Context, id string) (Attempt, bool, error) {
	b, err := s.rdb.GetDel(ctx, s.prefix+"attempt:"+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return Attempt{}, false, nil
	}
	if err != nil {
		return Attempt{}, false, err
	}
	var a Attempt
	if err := json.Unmarshal(b, &a); err != nil {
		return Attempt{}, false, err
	}
	return a, true, nil
}
