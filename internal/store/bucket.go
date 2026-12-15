package store

import (
	"context"
	_ "embed"

	"github.com/redis/go-redis/v9"
)

//go:embed bucket.lua
var bucketLua string

var bucketScript = redis.NewScript(bucketLua)

// TakeToken takes one token from the target's bucket (capacity perMinute,
// refilled continuously). The script uses the server clock.
func (s *Store) TakeToken(ctx context.Context, target string, perMinute int) (bool, error) {
	n, err := bucketScript.Run(ctx, s.rdb, []string{s.prefix + "bucket:" + target}, perMinute).Int()
	return n == 1, err
}
