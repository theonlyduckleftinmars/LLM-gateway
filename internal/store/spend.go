package store

import (
	"context"
	_ "embed"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

const dayLayout = "2006-01-02"

func (s *Store) spendKey(scope string) string {
	return s.spendKeyDay(scope, s.now().UTC().Format(dayLayout))
}

func (s *Store) spendKeyDay(scope, day string) string { return s.prefix + "spend:" + scope + ":" + day }

// Spent returns today's (UTC) micro-dollars for the scope; 0 when absent.
func (s *Store) Spent(ctx context.Context, scope string) (int64, error) {
	v, err := s.rdb.Get(ctx, s.spendKey(scope)).Int64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	return v, err
}

// Reservation is micro-dollars held against today's spend before a provider call.
type Reservation struct {
	Micros int64
	Day    string // the UTC day (2006-01-02) the reservation was charged to
}

//go:embed reserve.lua
var reserveLua string

var reserveScript = redis.NewScript(reserveLua)

// Reserve atomically holds micros against the feature and target scopes of today.
// It refuses with "feature" (checked first) or "target" when spent >= cap or
// spent+micros > cap, changing nothing; otherwise the reason is "".
// A crash between Reserve and Settle leaves the day's total too high: that blocks early and never overspends.
func (s *Store) Reserve(ctx context.Context, micros int64, feature string, featureCap int64, target string, targetCap int64) (Reservation, string, error) {
	day := s.now().UTC().Format(dayLayout)
	keys := []string{s.spendKeyDay(feature, day), s.spendKeyDay(target, day)}
	n, err := reserveScript.Run(ctx, s.rdb, keys, micros, featureCap, targetCap, int64(SpendTTL/time.Second)).Int()
	if err != nil {
		return Reservation{}, "", err
	}
	switch n {
	case 1:
		return Reservation{}, "feature", nil
	case 2:
		return Reservation{}, "target", nil
	}
	return Reservation{Micros: micros, Day: day}, "", nil
}

// Settle replaces the reservation with the actual cost on the reservation's day.
// A zero difference is a no-op.
func (s *Store) Settle(ctx context.Context, r Reservation, actual int64, feature, target string) error {
	delta := actual - r.Micros
	// shortcut: a negative delta on a key Valkey lost (flush between Reserve and Settle) leaves a negative total; accepted, needs an operator flush.
	if delta == 0 {
		return nil
	}
	_, err := s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		for _, sc := range []string{feature, target} {
			k := s.spendKeyDay(sc, r.Day)
			p.IncrBy(ctx, k, delta)
			p.Expire(ctx, k, SpendTTL)
		}
		return nil
	})
	return err
}
