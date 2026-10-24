package config

import "testing"

// base is the smallest valid environment.
func base(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HTTP_ADDR", "RUN_MIGRATIONS", "EVENTS_ENABLED", "EVENTS_AUTO_PROVISION", "AUTH_AUDIENCE", "CORS_ALLOWED_ORIGINS", "SNS_TOPIC_ARN_PREFIX"} {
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
	if c.HTTPAddr != ":8091" || !c.RunMigrations || !c.EventsEnabled || c.AutoProvision {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if len(c.Auth.Audiences) != 1 || c.Auth.Audiences[0] != "micro-api" || c.Auth.Issuer == "" || c.Auth.JWKSURL == "" || len(c.CORSAllowedOrigins) != 0 {
		t.Fatalf("unexpected auth/CORS defaults: %+v", c)
	}
}

func TestLoadOverrides(t *testing.T) {
	base(t)
	t.Setenv("HTTP_ADDR", ":9100")
	t.Setenv("RUN_MIGRATIONS", "false")
	t.Setenv("EVENTS_ENABLED", "false")
	t.Setenv("EVENTS_AUTO_PROVISION", "true")
	t.Setenv("AUTH_AUDIENCE", "inventory-api")
	t.Setenv("SNS_TOPIC_ARN_PREFIX", "arn:aws:sns:eu-north-1:123456789012:")
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://admin.example.com")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":9100" || c.RunMigrations || c.EventsEnabled || !c.AutoProvision ||
		len(c.Auth.Audiences) != 1 || c.Auth.Audiences[0] != "inventory-api" || len(c.CORSAllowedOrigins) != 1 {
		t.Fatalf("unexpected config: %+v", c)
	}
	if c.SNSTopicARNPrefix != "arn:aws:sns:eu-north-1:123456789012:" {
		t.Fatalf("SNSTopicARNPrefix = %q", c.SNSTopicARNPrefix)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := map[string]map[string]string{
		"missing database url": {"DATABASE_URL": ""},
		"missing auth issuer":  {"AUTH_ISSUER": ""},
		"missing jwks url":     {"AUTH_JWKS_URL": ""},
		"bad migrations flag":  {"RUN_MIGRATIONS": "maybe"},
		"bad events flag":      {"EVENTS_ENABLED": "maybe"},
		"bad provision flag":   {"EVENTS_AUTO_PROVISION": "maybe"},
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
