package config

import (
	"testing"
	"time"
)

func clear(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HTTP_ADDR", "REDIS_ADDR", "REDIS_PASSWORD", "DEDUPE_TTL", "EVENTS_AUTO_PROVISION", "REDIS_TLS"} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clear(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":8092" || c.RedisAddr != "localhost:6379" || c.DedupeTTL != 7*24*time.Hour || c.AutoProvision || c.RedisTLS {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestLoadOverrides(t *testing.T) {
	clear(t)
	t.Setenv("HTTP_ADDR", ":9200")
	t.Setenv("REDIS_ADDR", "redis:6379")
	t.Setenv("DEDUPE_TTL", "48h")
	t.Setenv("REDIS_TLS", "true")
	t.Setenv("EVENTS_AUTO_PROVISION", "true")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":9200" || c.RedisAddr != "redis:6379" || c.DedupeTTL != 48*time.Hour || !c.AutoProvision || !c.RedisTLS {
		t.Fatalf("unexpected config: %+v", c)
	}
}

func TestLoadErrors(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"bad ttl":       {"DEDUPE_TTL": "soon"},
		"zero ttl":      {"DEDUPE_TTL": "0s"},
		"bad provision": {"EVENTS_AUTO_PROVISION": "maybe"},
		"bad redis tls": {"REDIS_TLS": "maybe"},
	} {
		t.Run(name, func(t *testing.T) {
			clear(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}
