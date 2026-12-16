package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const secret = "sk-secret-value"

var prodEnv = Env{Environment: "production"}
var devEnv = Env{Environment: "development"}

func TestLoadProductionConfig(t *testing.T) {
	c, err := Load("../../configs/production.json", prodEnv, envMap(map[string]string{"ANTHROPIC_API_KEY": "sk-test"}))
	if err != nil {
		t.Fatal(err)
	}
	f := c.Features["explain"]
	if len(f.Targets) != 1 || f.Targets[0] != "haiku" || f.MaxTokensCap != 200 ||
		f.DayCapMicros() != 100000 || f.CacheDays != 30 || len(f.Verdicts) != 12 || f.ID != "explain" {
		t.Fatalf("bad feature: %+v", f)
	}
	h := c.Targets["haiku"]
	if h.Model != "claude-haiku-5-5" || h.Key != "sk-test" || h.Timeout() != 6*time.Second ||
		h.DayCapMicros() != 100000 || h.ID != "haiku" {
		t.Fatalf("bad target: model=%q timeout=%v cap=%d", h.Model, h.Timeout(), h.DayCapMicros())
	}
}

func TestCostMicros(t *testing.T) {
	h := Target{USDPerMTokIn: 0.10, USDPerMTokOut: 0.50}
	for _, c := range []struct {
		in, out int
		want    int64
	}{{500, 120, 110}, {1, 0, 1}, {0, 0, 0}} {
		if got := h.CostMicros(c.in, c.out); got != c.want {
			t.Errorf("CostMicros(%d,%d)=%d want %d", c.in, c.out, got, c.want)
		}
	}
}

func TestAllowsVerdict(t *testing.T) {
	f := Feature{Verdicts: []string{"size"}}
	if !f.AllowsVerdict("ok") || !f.AllowsVerdict("size") || f.AllowsVerdict("word") {
		t.Fatal("AllowsVerdict wrong")
	}
}

func TestLoadDevelopmentAllowsHTTPWithoutKey(t *testing.T) {
	if _, err := Load("../../configs/development.json", devEnv, envMap(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("../../configs/development.json", prodEnv, envMap(nil)); err == nil {
		t.Fatal("production env must refuse the development config")
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load("nope.json", prodEnv, envMap(nil)); err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadRejectsTrailingData(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	b, _ := os.ReadFile("../../configs/production.json")
	if err := os.WriteFile(p, append(b, []byte(`{}`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p, prodEnv, envMap(map[string]string{"ANTHROPIC_API_KEY": secret})); err == nil {
		t.Fatal("expected error")
	}
}

type raw = map[string]any

func baseConfig(t *testing.T) raw {
	t.Helper()
	b, err := os.ReadFile("../../configs/production.json")
	if err != nil {
		t.Fatal(err)
	}
	var m raw
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func feat(m raw) raw { return m["features"].(raw)["explain"].(raw) }
func targ(m raw) raw { return m["targets"].(raw)["haiku"].(raw) }

func TestLoadRejects(t *testing.T) {
	good := map[string]string{"ANTHROPIC_API_KEY": secret}
	cases := []struct {
		name   string
		mutate func(m raw)
		env    Env
		getenv map[string]string
	}{
		{"unknown field", func(m raw) { m["extra"] = 1 }, prodEnv, nil},
		{"unknown target field", func(m raw) { targ(m)["extra"] = 1 }, prodEnv, nil},
		{"bad feature id", func(m raw) { m["features"].(raw)["Bad!"] = feat(m) }, prodEnv, nil},
		{"no features", func(m raw) { m["features"] = raw{} }, prodEnv, nil},
		{"no targets in feature", func(m raw) { feat(m)["targets"] = []any{} }, prodEnv, nil},
		{"duplicate target", func(m raw) { feat(m)["targets"] = []any{"haiku", "haiku"} }, prodEnv, nil},
		{"undefined target", func(m raw) { feat(m)["targets"] = []any{"haiku", "ghost"} }, prodEnv, nil},
		{"unused target", func(m raw) { m["targets"].(raw)["spare"] = targ(m) }, prodEnv, nil},
		{"cap zero", func(m raw) { feat(m)["max_tokens_cap"] = 0 }, prodEnv, nil},
		{"cap big", func(m raw) { feat(m)["max_tokens_cap"] = 4097 }, prodEnv, nil},
		{"feature usd zero", func(m raw) { feat(m)["usd_per_day"] = 0 }, prodEnv, nil},
		{"cache negative", func(m raw) { feat(m)["cache_days"] = -1 }, prodEnv, nil},
		{"cache big", func(m raw) { feat(m)["cache_days"] = 91 }, prodEnv, nil},
		{"order fastest", func(m raw) { feat(m)["order"] = "fastest" }, prodEnv, nil},
		{"verdict ok", func(m raw) { feat(m)["verdicts"] = []any{"ok"} }, prodEnv, nil},
		{"verdict bad", func(m raw) { feat(m)["verdicts"] = []any{"Bad1"} }, prodEnv, nil},
		{"verdict dup", func(m raw) { feat(m)["verdicts"] = []any{"size", "size"} }, prodEnv, nil},
		{"bad adapter", func(m raw) { targ(m)["adapter"] = "gemini" }, prodEnv, nil},
		{"url unparsable", func(m raw) { targ(m)["base_url"] = "://x" }, prodEnv, nil},
		{"url userinfo", func(m raw) { targ(m)["base_url"] = "https://u:p@api.anthropic.com" }, prodEnv, nil},
		{"url query", func(m raw) { targ(m)["base_url"] = "https://api.anthropic.com?a=1" }, prodEnv, nil},
		{"url fragment", func(m raw) { targ(m)["base_url"] = "https://api.anthropic.com#x" }, prodEnv, nil},
		{"url http in prod", func(m raw) { targ(m)["base_url"] = "http://api.anthropic.com" }, prodEnv, nil},
		{"url scheme", func(m raw) { targ(m)["base_url"] = "ftp://api.anthropic.com" }, devEnv, nil},
		{"model empty", func(m raw) { targ(m)["model"] = "" }, prodEnv, nil},
		{"model long", func(m raw) { targ(m)["model"] = strings.Repeat("m", 129) }, prodEnv, nil},
		{"price in negative", func(m raw) { targ(m)["usd_per_mtok_in"] = -1 }, prodEnv, nil},
		{"price out negative", func(m raw) { targ(m)["usd_per_mtok_out"] = -1 }, prodEnv, nil},
		{"target usd zero", func(m raw) { targ(m)["usd_per_day"] = 0 }, prodEnv, nil},
		{"per_minute zero", func(m raw) { targ(m)["per_minute"] = 0 }, prodEnv, nil},
		{"per_minute big", func(m raw) { targ(m)["per_minute"] = 10001 }, prodEnv, nil},
		{"timeout small", func(m raw) { targ(m)["timeout_ms"] = 99 }, prodEnv, nil},
		{"timeout big", func(m raw) { targ(m)["timeout_ms"] = 30001 }, prodEnv, nil},
		{"key_env bad", func(m raw) { targ(m)["key_env"] = "lower_case" }, prodEnv, map[string]string{"lower_case": secret}},
		{"key_env not a provider key", func(m raw) { targ(m)["key_env"] = "GATEWAY_TOKEN" }, prodEnv, map[string]string{"GATEWAY_TOKEN": secret}},
		{"key_env empty openai prod", func(m raw) {
			targ(m)["adapter"] = "openai"
			targ(m)["key_env"] = ""
		}, prodEnv, nil},
		{"feature usd over ceiling", func(m raw) { feat(m)["usd_per_day"] = 100.01 }, prodEnv, nil},
		{"feature usd huge", func(m raw) { feat(m)["usd_per_day"] = 1e300 }, prodEnv, nil},
		{"target usd over ceiling", func(m raw) { targ(m)["usd_per_day"] = 100.01 }, prodEnv, nil},
		{"price in over ceiling", func(m raw) { targ(m)["usd_per_mtok_in"] = 1000.01 }, prodEnv, nil},
		{"price out over ceiling", func(m raw) { targ(m)["usd_per_mtok_out"] = 1000.01 }, prodEnv, nil},
		{"url loopback", func(m raw) { targ(m)["base_url"] = "https://127.0.0.1" }, prodEnv, nil},
		{"url localhost", func(m raw) { targ(m)["base_url"] = "https://localhost" }, prodEnv, nil},
		{"url sub localhost", func(m raw) { targ(m)["base_url"] = "https://api.localhost" }, prodEnv, nil},
		{"url localhost dot", func(m raw) { targ(m)["base_url"] = "https://LOCALHOST." }, prodEnv, nil},
		{"url private", func(m raw) { targ(m)["base_url"] = "https://10.0.0.5" }, prodEnv, nil},
		{"url loopback v6", func(m raw) { targ(m)["base_url"] = "https://[::1]" }, prodEnv, nil},
		{"url link local", func(m raw) { targ(m)["base_url"] = "https://169.254.1.1" }, prodEnv, nil},
		{"url unspecified", func(m raw) { targ(m)["base_url"] = "https://0.0.0.0" }, prodEnv, nil},
		{"url mapped loopback", func(m raw) { targ(m)["base_url"] = "https://[::ffff:127.0.0.1]" }, prodEnv, nil},
		{"url multicast", func(m raw) { targ(m)["base_url"] = "https://224.0.0.1" }, prodEnv, nil},
		{"url port only", func(m raw) { targ(m)["base_url"] = "https://:443" }, prodEnv, nil},
		{"url port only path", func(m raw) { targ(m)["base_url"] = "https://:443/x" }, prodEnv, nil},
		{"url empty host", func(m raw) { targ(m)["base_url"] = "https:///x" }, prodEnv, nil},
		{"price in zero in prod", func(m raw) { targ(m)["usd_per_mtok_in"] = 0 }, prodEnv, nil},
		{"price out zero in prod", func(m raw) { targ(m)["usd_per_mtok_out"] = 0 }, prodEnv, nil},
		{"key_env empty in prod", func(m raw) { targ(m)["key_env"] = "" }, prodEnv, nil},
		{"key_env empty anthropic dev", func(m raw) { targ(m)["key_env"] = "" }, devEnv, nil},
		{"key missing", func(m raw) {}, prodEnv, map[string]string{}},
		{"key whitespace", func(m raw) {}, prodEnv, map[string]string{"ANTHROPIC_API_KEY": secret + " x"}},
		{"key control", func(m raw) {}, prodEnv, map[string]string{"ANTHROPIC_API_KEY": secret + "\n"}},
		{"key long", func(m raw) {}, prodEnv, map[string]string{"ANTHROPIC_API_KEY": secret + strings.Repeat("k", 512)}},
		{"stray key", func(m raw) {}, prodEnv, map[string]string{"ANTHROPIC_API_KEY": secret, "GROQ_API_KEY": secret}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := baseConfig(t)
			c.mutate(m)
			b, _ := json.Marshal(m)
			p := filepath.Join(t.TempDir(), "c.json")
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
			env := good
			if c.getenv != nil {
				env = c.getenv
			}
			_, err := Load(p, c.env, envMap(env))
			if err == nil {
				t.Fatal("expected error")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatal("error leaks key value")
			}
		})
	}
}

func TestLoadRejectsBadTargetID(t *testing.T) {
	m := baseConfig(t)
	m["targets"].(raw)["Bad!"] = targ(m)
	feat(m)["targets"] = []any{"Bad!", "haiku"}
	b, _ := json.Marshal(m)
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(p, prodEnv, envMap(map[string]string{"ANTHROPIC_API_KEY": secret}))
	if err == nil || !strings.Contains(err.Error(), "target id") {
		t.Fatalf("expected target id error, got %v", err)
	}
}

func TestLoadAcceptsCeilings(t *testing.T) {
	m := baseConfig(t)
	feat(m)["usd_per_day"] = 100
	targ(m)["usd_per_day"] = 100
	targ(m)["usd_per_mtok_in"] = 1000
	targ(m)["usd_per_mtok_out"] = 1000
	b, _ := json.Marshal(m)
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p, prodEnv, envMap(map[string]string{"ANTHROPIC_API_KEY": secret})); err != nil {
		t.Fatal(err)
	}
}

func TestLoadEmptyProviderKeyCountsAsUnset(t *testing.T) {
	_, err := Load("../../configs/development.json", devEnv, envMap(map[string]string{"ANTHROPIC_API_KEY": ""}))
	if err != nil {
		t.Fatal(err)
	}
}

func TestLoadRejectsOpenAIEmptyKeyEnvInProd(t *testing.T) {
	m := baseConfig(t)
	targ(m)["adapter"] = "openai"
	targ(m)["key_env"] = ""
	b, _ := json.Marshal(m)
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(p, prodEnv, envMap(map[string]string{}))
	if err == nil || !strings.Contains(err.Error(), "key_env is required") {
		t.Fatalf("want key_env is required, got %v", err)
	}
}

func TestCacheIDReserved(t *testing.T) {
	for _, what := range []string{"target", "feature"} {
		m := baseConfig(t)
		if what == "target" {
			m["targets"].(raw)["cache"] = targ(m)
			feat(m)["targets"] = []any{"cache", "haiku"}
		} else {
			m["features"].(raw)["cache"] = feat(m)
		}
		b, _ := json.Marshal(m)
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(p, prodEnv, envMap(map[string]string{"ANTHROPIC_API_KEY": secret}))
		if err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("%s named cache: %v", what, err)
		}
	}
}

func TestLoadLoadtestConfig(t *testing.T) {
	c, err := Load("../../configs/loadtest.json", devEnv, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Features["explain"].Targets; len(got) != 2 || got[0] != "fake_a" || got[1] != "fake_b" {
		t.Fatalf("targets: %v", got)
	}
}

func TestLoadAcceptsOrder(t *testing.T) {
	for _, o := range []string{"", "configured", "cost_per_ok"} {
		m := baseConfig(t)
		feat(m)["order"] = o
		b, _ := json.Marshal(m)
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p, prodEnv, envMap(map[string]string{"ANTHROPIC_API_KEY": secret})); err != nil {
			t.Fatalf("order %q: %v", o, err)
		}
	}
}
