package store

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// StatsTTL keeps a day's counters long enough to read today and yesterday.
const StatsTTL = 72 * time.Hour

// Stat is what a target cost and how many answers were accepted.
type Stat struct{ CostMicros, OK int64 }

func (s *Store) statsKey(feature, target, day string) string {
	return s.prefix + "stats:" + feature + ":" + target + ":" + day
}

func (s *Store) bump(ctx context.Context, feature, target, field string, n int64) error {
	k := s.statsKey(feature, target, s.now().UTC().Format(dayLayout))
	_, err := s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.HIncrBy(ctx, k, field, n)
		p.Expire(ctx, k, StatsTTL)
		return nil
	})
	return err
}

func (s *Store) RecordCost(ctx context.Context, feature, target string, micros int64) error {
	return s.bump(ctx, feature, target, "cost", micros)
}

func (s *Store) RecordOK(ctx context.Context, feature, target string) error {
	return s.bump(ctx, feature, target, "ok", 1)
}

// Stats sums today (UTC) and yesterday for each target in one pipeline.
func (s *Store) Stats(ctx context.Context, feature string, targets []string) (map[string]Stat, error) {
	now := s.now().UTC()
	days := []string{now.Format(dayLayout), now.AddDate(0, 0, -1).Format(dayLayout)}
	cmds := make([]*redis.SliceCmd, 0, len(targets)*len(days))
	_, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for _, t := range targets {
			for _, d := range days {
				cmds = append(cmds, p.HMGet(ctx, s.statsKey(feature, t, d), "cost", "ok"))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]Stat, len(targets))
	for i, c := range cmds {
		t := targets[i/len(days)]
		st := out[t]
		for j, dst := range []*int64{&st.CostMicros, &st.OK} {
			v, ok := c.Val()[j].(string)
			if !ok {
				continue
			}
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("store: bad stats field for %s", t)
			}
			*dst += n
		}
		out[t] = st
	}
	return out, nil
}
