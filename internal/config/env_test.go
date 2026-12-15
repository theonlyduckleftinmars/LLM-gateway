package config

import (
	"strings"
	"testing"
)

const testToken = "tok_0123456789012345678901234567890123456789012345"

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func validEnv() map[string]string {
	return map[string]string{
		"ENVIRONMENT":    "production",
		"GATEWAY_TOKEN":  testToken,
		"REDIS_URL":      "redis://localhost:6379/0",
		"GATEWAY_CONFIG": "configs/production.json",
	}
}

func TestLoadEnv(t *testing.T) {
	e, err := LoadEnv(envMap(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if e.Port != "8080" || e.Development() {
		t.Fatalf("unexpected env: port=%q dev=%v", e.Port, e.Development())
	}
	m := validEnv()
	m["ENVIRONMENT"] = "development"
	m["PORT"] = "9000"
	e, err = LoadEnv(envMap(m))
	if err != nil || !e.Development() || e.Port != "9000" {
		t.Fatalf("dev env failed: %v", err)
	}
}

func TestLoadEnvRejects(t *testing.T) {
	cases := map[string]map[string]string{
		"environment":       {"ENVIRONMENT": "staging"},
		"environment empty": {"ENVIRONMENT": ""},
		"token short":       {"GATEWAY_TOKEN": "short"},
		"token chars":       {"GATEWAY_TOKEN": testToken + "!"},
		"token empty":       {"GATEWAY_TOKEN": ""},
		"redis scheme":      {"REDIS_URL": "http://localhost:6379"},
		"redis unparsable":  {"REDIS_URL": "://bad"},
		"redis empty":       {"REDIS_URL": ""},
		"config empty":      {"GATEWAY_CONFIG": ""},
		"port zero":         {"PORT": "0"},
		"port big":          {"PORT": "65536"},
		"port text":         {"PORT": "abc"},
	}
	for name, over := range cases {
		t.Run(name, func(t *testing.T) {
			m := validEnv()
			for k, v := range over {
				m[k] = v
			}
			_, err := LoadEnv(envMap(m))
			if err == nil {
				t.Fatal("expected error")
			}
			if strings.Contains(err.Error(), m["GATEWAY_TOKEN"]) && m["GATEWAY_TOKEN"] != "" {
				t.Fatal("error leaks token")
			}
		})
	}
}

func TestLoadEnvRedisErrorHidesPassword(t *testing.T) {
	m := validEnv()
	m["REDIS_URL"] = "redis://user:hunter2-secret@host:notaport/0"
	_, err := LoadEnv(envMap(m))
	if err == nil || strings.Contains(err.Error(), "hunter2-secret") {
		t.Fatalf("want error without password, got %v", err)
	}
}
