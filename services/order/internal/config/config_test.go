package config

import (
	"reflect"
	"testing"
	"time"
)

// base is the smallest valid environment.
func base(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"HTTP_ADDR", "REDIS_ADDR", "CACHE_TTL", "RUN_MIGRATIONS", "EVENTS_ENABLED",
		"EVENTS_AUTO_PROVISION", "AUTH_AUDIENCE", "CORS_ALLOWED_ORIGINS", "REDIS_TLS", "SNS_TOPIC_ARN_PREFIX",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("AUTH_ISSUER", "http://idp.example/realms/micro")
	t.Setenv("AUTH_JWKS_URL", "http://idp.example/realms/micro/certs")
}

func TestLoadDefaults(t *testing.T) {
	base(t)

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":8090" || c.RedisAddr != "localhost:6379" || c.CacheTTL != 5*time.Minute ||
		!c.RunMigrations || !c.EventsEnabled || c.AutoProvision {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.Auth.Issuer != "http://idp.example/realms/micro" || c.Auth.JWKSURL != "http://idp.example/realms/micro/certs" ||
		len(c.Auth.Audiences) != 1 || c.Auth.Audiences[0] != "micro-api" {
		t.Fatalf("unexpected auth config: %+v", c.Auth)
	}
	if len(c.CORSAllowedOrigins) != 0 {
		t.Fatalf("CORS must be off by default, got %v", c.CORSAllowedOrigins)
	}
	if c.RedisTLS || c.SNSTopicARNPrefix != "" {
		t.Fatalf("TLS and the ARN prefix are off by default: %+v", c)
	}
}

func TestLoadOverrides(t *testing.T) {
	base(t)
	t.Setenv("HTTP_ADDR", ":9000")
	t.Setenv("CACHE_TTL", "30s")
	t.Setenv("RUN_MIGRATIONS", "false")
	t.Setenv("EVENTS_ENABLED", "false")
	t.Setenv("EVENTS_AUTO_PROVISION", "true")
	t.Setenv("AUTH_AUDIENCE", "orders-api, web-client-id")
	t.Setenv("REDIS_TLS", "true")
	t.Setenv("SNS_TOPIC_ARN_PREFIX", "arn:aws:sns:eu-north-1:123456789012:")
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://app.example.com, https://admin.example.com")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":9000" || c.CacheTTL != 30*time.Second || c.RunMigrations || c.EventsEnabled || !c.AutoProvision {
		t.Fatalf("unexpected config: %+v", c)
	}
	if !c.RedisTLS || c.SNSTopicARNPrefix != "arn:aws:sns:eu-north-1:123456789012:" {
		t.Errorf("TLS %v, prefix %q", c.RedisTLS, c.SNSTopicARNPrefix)
	}
	if want := []string{"orders-api", "web-client-id"}; !reflect.DeepEqual(c.Auth.Audiences, want) {
		t.Errorf("audiences = %q, want %q", c.Auth.Audiences, want)
	}
	if want := []string{"https://app.example.com", "https://admin.example.com"}; !reflect.DeepEqual(c.CORSAllowedOrigins, want) {
		t.Errorf("origins = %q, want %q", c.CORSAllowedOrigins, want)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := map[string]map[string]string{
		"missing database url": {"DATABASE_URL": ""},
		"missing auth issuer":  {"AUTH_ISSUER": ""},
		"missing jwks url":     {"AUTH_JWKS_URL": ""},
		"bad ttl":              {"CACHE_TTL": "soon"},
		"non-positive ttl":     {"CACHE_TTL": "0s"},
		"bad migrations flag":  {"RUN_MIGRATIONS": "maybe"},
		"bad events flag":      {"EVENTS_ENABLED": "maybe"},
		"bad provision flag":   {"EVENTS_AUTO_PROVISION": "maybe"},
		"bad redis tls flag":   {"REDIS_TLS": "maybe"},
	}
	for name, env := range tests {
		t.Run(name, func(t *testing.T) {
			base(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}
