// Package config loads and validates the process environment and the
// per-environment JSON config. Errors name fields, never secret values.
package config

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/redis/go-redis/v9"
)

// ProviderKeyEnvs are the provider key variables a target may name.
var ProviderKeyEnvs = []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GROQ_API_KEY"}

var tokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]{43,256}$`)

// Env is the validated process environment.
type Env struct{ Environment, Port, GatewayToken, RedisURL, ConfigPath string }

// Development reports whether ENVIRONMENT is development.
func (e Env) Development() bool { return e.Environment == "development" }

// LoadEnv reads and validates the environment. It never echoes values.
func LoadEnv(getenv func(string) string) (Env, error) {
	e := Env{
		Environment:  getenv("ENVIRONMENT"),
		Port:         getenv("PORT"),
		GatewayToken: getenv("GATEWAY_TOKEN"),
		RedisURL:     getenv("REDIS_URL"),
		ConfigPath:   getenv("GATEWAY_CONFIG"),
	}
	if e.Environment != "development" && e.Environment != "production" {
		return Env{}, errors.New("ENVIRONMENT must be development or production")
	}
	if !tokenRE.MatchString(e.GatewayToken) {
		return Env{}, errors.New("GATEWAY_TOKEN must be 43 to 256 characters of A-Z a-z 0-9 _ -")
	}
	opts, err := redis.ParseURL(e.RedisURL)
	if err != nil || opts == nil || !(hasPrefix(e.RedisURL, "redis://") || hasPrefix(e.RedisURL, "rediss://")) {
		// err is dropped on purpose: it can quote the URL, which holds a password.
		return Env{}, errors.New("REDIS_URL must be a valid redis:// or rediss:// URL")
	}
	if e.ConfigPath == "" {
		return Env{}, errors.New("GATEWAY_CONFIG must not be empty")
	}
	if e.Port == "" {
		e.Port = "8080"
	}
	if p, err := strconv.Atoi(e.Port); err != nil || p < 1 || p > 65535 {
		return Env{}, fmt.Errorf("PORT must be 1 to 65535")
	}
	return e, nil
}

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }
