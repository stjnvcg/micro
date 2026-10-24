// Package config loads the inventory-service settings from environment variables.
package config

import (
	"micro.local/pkg/auth"
	"micro.local/pkg/envx"
	"micro.local/pkg/httpx"
)

type Config struct {
	HTTPAddr      string
	DatabaseURL   string
	RunMigrations bool
	// EventsEnabled turns the outbox relay and the order-events consumer on.
	EventsEnabled bool
	// AutoProvision creates the SNS/SQS resources at startup (local development only).
	AutoProvision bool

	// SNSTopicARNPrefix, for example "arn:aws:sns:eu-north-1:123456789012:", lets the service
	// publish without looking topics up (and so without sns:CreateTopic). Empty = look them up.
	SNSTopicARNPrefix string

	// Auth trusts access tokens of one OpenID Connect provider.
	Auth auth.Config
	// CORSAllowedOrigins lists the browser origins allowed to call the API (an admin web app).
	CORSAllowedOrigins []string
}

func Load() (Config, error) {
	var (
		c   Config
		err error
	)
	c.HTTPAddr = envx.String("HTTP_ADDR", ":8091")
	c.SNSTopicARNPrefix = envx.String("SNS_TOPIC_ARN_PREFIX", "")

	if c.DatabaseURL, err = envx.Required("DATABASE_URL"); err != nil {
		return Config{}, err
	}
	if c.RunMigrations, err = envx.Bool("RUN_MIGRATIONS", true); err != nil {
		return Config{}, err
	}
	if c.EventsEnabled, err = envx.Bool("EVENTS_ENABLED", true); err != nil {
		return Config{}, err
	}
	if c.AutoProvision, err = envx.Bool("EVENTS_AUTO_PROVISION", false); err != nil {
		return Config{}, err
	}

	if c.Auth.Issuer, err = envx.Required("AUTH_ISSUER"); err != nil {
		return Config{}, err
	}
	if c.Auth.JWKSURL, err = envx.Required("AUTH_JWKS_URL"); err != nil {
		return Config{}, err
	}
	// Comma-separated: with Cognito, the app client ids (web, mobile, service) allowed to call the API.
	c.Auth.Audiences = httpx.SplitList(envx.String("AUTH_AUDIENCE", "micro-api"))
	c.CORSAllowedOrigins = httpx.SplitList(envx.String("CORS_ALLOWED_ORIGINS", ""))
	return c, nil
}
