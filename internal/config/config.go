package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// ReservedID names the answer cache in attempts and in "exclude"; no feature or target may use it.
const ReservedID = "cache"

const (
	microsPerUSD  = 1e6
	maxUSDPerDay  = 100.0  // owner ruling: dollar ceilings
	maxUSDPerMTok = 1000.0 // per million tokens
)

var (
	idRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	verdictRE = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

// Target is one provider and model with its prices and limits.
type Target struct {
	ID            string  `json:"-"`
	Adapter       string  `json:"adapter"` // "openai" | "anthropic"
	BaseURL       string  `json:"base_url"`
	KeyEnv        string  `json:"key_env"`
	Model         string  `json:"model"`
	USDPerMTokIn  float64 `json:"usd_per_mtok_in"`
	USDPerMTokOut float64 `json:"usd_per_mtok_out"`
	USDPerDay     float64 `json:"usd_per_day"`
	PerMinute     int     `json:"per_minute"`
	TimeoutMS     int     `json:"timeout_ms"`
	Key           string  `json:"-"`
}

// Timeout is the per-attempt timeout.
func (t Target) Timeout() time.Duration { return time.Duration(t.TimeoutMS) * time.Millisecond }

// ByCostPerOK reports whether the feature orders its targets by cost per accepted answer.
func (f Feature) ByCostPerOK() bool { return f.Order == "cost_per_ok" }

// DayCapMicros is the daily cap in micro-dollars.
func (t Target) DayCapMicros() int64 { return toMicros(t.USDPerDay) }

// CostMicros is ceil((in*priceIn + out*priceOut) / 1e6), prices in micro-dollars per million tokens.
func (t Target) CostMicros(tokensIn, tokensOut int) int64 {
	total := int64(tokensIn)*toMicros(t.USDPerMTokIn) + int64(tokensOut)*toMicros(t.USDPerMTokOut)
	return (total + 1_000_000 - 1) / 1_000_000
}

// Feature is an ordered list of targets plus its limits.
type Feature struct {
	ID           string   `json:"-"`
	Targets      []string `json:"targets"`
	MaxTokensCap int      `json:"max_tokens_cap"`
	USDPerDay    float64  `json:"usd_per_day"`
	CacheDays    int      `json:"cache_days"`
	Verdicts     []string `json:"verdicts"`
	Order        string   `json:"order"` // "", "configured" or "cost_per_ok"
}

// DayCapMicros is the daily cap in micro-dollars.
func (f Feature) DayCapMicros() int64 { return toMicros(f.USDPerDay) }

// AllowsVerdict reports whether v is "ok" or one of the feature's verdicts.
func (f Feature) AllowsVerdict(v string) bool { return v == "ok" || slices.Contains(f.Verdicts, v) }

// Config is the validated config file.
type Config struct {
	Features map[string]Feature `json:"features"`
	Targets  map[string]Target  `json:"targets"`
}

func toMicros(usd float64) int64 { return int64(math.Round(usd * microsPerUSD)) }

// Load reads, strictly decodes and validates the config, and resolves each target's key.
func Load(path string, env Env, getenv func(string) string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("config: cannot read config file")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config: invalid JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("config: trailing data after JSON document")
	}
	if err := c.validate(env, getenv); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) validate(env Env, getenv func(string) string) error {
	if len(c.Features) == 0 {
		return errors.New("config: features must not be empty")
	}
	used := map[string]bool{}
	for _, id := range sortedKeys(c.Features) {
		f := c.Features[id]
		f.ID = id
		if err := f.validate(c.Targets, used); err != nil {
			return err
		}
		c.Features[id] = f
	}
	keyEnvs := map[string]bool{}
	for _, id := range sortedKeys(c.Targets) {
		t := c.Targets[id]
		t.ID = id
		if !used[id] {
			return fmt.Errorf("config: target %q is used by no feature", id)
		}
		if err := t.validate(env, getenv); err != nil {
			return err
		}
		if t.KeyEnv != "" {
			keyEnvs[t.KeyEnv] = true
			t.Key = getenv(t.KeyEnv)
		}
		c.Targets[id] = t
	}
	for _, name := range ProviderKeyEnvs {
		if getenv(name) != "" && !keyEnvs[name] {
			return fmt.Errorf("config: %s is set but no target uses it", name)
		}
	}
	return nil
}

func (f Feature) validate(targets map[string]Target, used map[string]bool) error {
	p := fmt.Sprintf("config: feature %q: ", f.ID)
	if !idRE.MatchString(f.ID) {
		return fmt.Errorf("config: feature id %q is invalid", f.ID)
	}
	if f.ID == ReservedID {
		return fmt.Errorf("config: feature id %q is reserved", f.ID)
	}
	if len(f.Targets) == 0 {
		return errors.New(p + "targets must not be empty")
	}
	seen := map[string]bool{}
	for _, t := range f.Targets {
		if seen[t] {
			return fmt.Errorf("%stargets lists %q twice", p, t)
		}
		seen[t] = true
		if _, ok := targets[t]; !ok {
			return fmt.Errorf("%starget %q is not defined", p, t)
		}
		used[t] = true
	}
	switch {
	case f.MaxTokensCap < 1 || f.MaxTokensCap > 4096:
		return errors.New(p + "max_tokens_cap must be 1 to 4096")
	case !(f.USDPerDay > 0) || f.USDPerDay > maxUSDPerDay:
		return errors.New(p + "usd_per_day must be above 0 and at most 100")
	case f.CacheDays < 0 || f.CacheDays > 90:
		return errors.New(p + "cache_days must be 0 to 90")
	}
	if f.Order != "" && f.Order != "configured" && f.Order != "cost_per_ok" {
		return errors.New(p + `order must be "configured" or "cost_per_ok"`)
	}
	vs := map[string]bool{}
	for _, v := range f.Verdicts {
		if v == "ok" || !verdictRE.MatchString(v) || vs[v] {
			return fmt.Errorf("%sverdicts has an invalid or duplicate entry", p)
		}
		vs[v] = true
	}
	return nil
}

func (t Target) validate(env Env, getenv func(string) string) error {
	p := fmt.Sprintf("config: target %q: ", t.ID)
	if !idRE.MatchString(t.ID) {
		return fmt.Errorf("config: target id %q is invalid", t.ID)
	}
	if t.ID == ReservedID {
		return fmt.Errorf("config: target id %q is reserved", t.ID)
	}
	if t.Adapter != "openai" && t.Adapter != "anthropic" {
		return errors.New(p + "adapter must be openai or anthropic")
	}
	if err := validBaseURL(t.BaseURL, env.Development()); err != nil {
		return errors.New(p + err.Error())
	}
	switch {
	case t.Model == "" || len(t.Model) > 128:
		return errors.New(p + "model must be 1 to 128 bytes")
	case !env.Development() && (t.USDPerMTokIn == 0 || t.USDPerMTokOut == 0):
		return errors.New(p + "prices must be above 0 outside development")
	case !(t.USDPerMTokIn >= 0) || !(t.USDPerMTokOut >= 0) ||
		t.USDPerMTokIn > maxUSDPerMTok || t.USDPerMTokOut > maxUSDPerMTok:
		return errors.New(p + "prices must be 0 to 1000 per million tokens")
	case !(t.USDPerDay > 0) || t.USDPerDay > maxUSDPerDay:
		return errors.New(p + "usd_per_day must be above 0 and at most 100")
	case t.PerMinute < 1 || t.PerMinute > 10000:
		return errors.New(p + "per_minute must be 1 to 10000")
	case t.TimeoutMS < 100 || t.TimeoutMS > 30000:
		return errors.New(p + "timeout_ms must be 100 to 30000")
	}
	if t.KeyEnv == "" {
		if t.Adapter == "openai" && env.Development() {
			return nil
		}
		return errors.New(p + "key_env is required")
	}
	if !slices.Contains(ProviderKeyEnvs, t.KeyEnv) {
		return errors.New(p + "key_env must be a provider key variable")
	}
	return validKey(p+"key from "+t.KeyEnv, getenv(t.KeyEnv))
}

func validBaseURL(raw string, dev bool) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Hostname() == "":
		return errors.New("base_url is not a valid URL")
	case u.User != nil || strings.ContainsAny(raw, "?#"):
		return errors.New("base_url must not have userinfo, query or fragment")
	case dev && (u.Scheme == "https" || u.Scheme == "http"):
		return nil
	case u.Scheme == "https":
		return publicHost(u.Hostname())
	}
	return errors.New("base_url must be https")
}

// publicHost refuses localhost names and loopback, unspecified, private or link-local literal IPs.
func publicHost(h string) error {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return errors.New("base_url must not be localhost outside development")
	}
	if a, err := netip.ParseAddr(h); err == nil {
		a = a.Unmap()
		if a.IsLoopback() || a.IsUnspecified() || a.IsPrivate() || a.IsLinkLocalUnicast() ||
			a.IsLinkLocalMulticast() || a.IsMulticast() {
			return errors.New("base_url must not be a local or private address outside development")
		}
	}
	return nil
}

func validKey(what, v string) error {
	if v == "" {
		return errors.New(what + " is missing")
	}
	if len(v) > 512 {
		return errors.New(what + " is longer than 512 bytes")
	}
	if strings.IndexFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New(what + " has whitespace or control characters")
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
