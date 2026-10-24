// Package config loads the order-service settings from environment variables.
package config

import (
	"time"

	"micro.local/pkg/auth"
	"micro.local/pkg/envx"
	"micro.local/pkg/httpx"
)

type Config struct {
	HTTPAddr      string
	DatabaseURL   string
	RedisAddr     string
	RedisPassword string
	// RedisTLS turns on TLS to Redis (ElastiCache with in-transit encryption).
	RedisTLS      bool
	CacheTTL      time.Duration
	RunMigrations bool
	// EventsEnabled turns the outbox relay and the inventory-events consumer on. Events
	// are still written to the outbox when it is off, and are published once it is on again.
	EventsEnabled bool
	// AutoProvision creates the SNS/SQS resources at startup (local development only).
	// In AWS they come from Terraform and the service needs no create permissions.
	AutoProvision bool

	// SNSTopicARNPrefix, for example "arn:aws:sns:eu-north-1:123456789012:", lets the service
	// publish without looking topics up (and so without sns:CreateTopic). Empty = look them up.
	SNSTopicARNPrefix string

	// Auth trusts access tokens of one OpenID Connect provider.
	Auth auth.Config
	// CORSAllowedOrigins lists the browser origins (web app) allowed to call the API.
	CORSAllowedOrigins []string
}

func Load() (Config, error) {
	var (
		c   Config
		err error
	)
	c.HTTPAddr = envx.String("HTTP_ADDR", ":8090")
	c.RedisAddr = envx.String("REDIS_ADDR", "localhost:6379")
	c.RedisPassword = envx.String("REDIS_PASSWORD", "")
	c.SNSTopicARNPrefix = envx.String("SNS_TOPIC_ARN_PREFIX", "")

	if c.DatabaseURL, err = envx.Required("DATABASE_URL"); err != nil {
		return Config{}, err
	}
	if c.CacheTTL, err = envx.PositiveDuration("CACHE_TTL", 5*time.Minute); err != nil {
		return Config{}, err
	}
	if c.RedisTLS, err = envx.Bool("REDIS_TLS", false); err != nil {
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
