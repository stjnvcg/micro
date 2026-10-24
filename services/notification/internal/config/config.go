// Package config loads the notification-service settings from environment variables.
package config

import (
	"time"

	"micro.local/pkg/envx"
)

type Config struct {
	HTTPAddr      string
	RedisAddr     string
	RedisPassword string
	// RedisTLS turns on TLS to Redis (ElastiCache with in-transit encryption).
	RedisTLS bool
	// DedupeTTL is how long handled event ids are remembered. It must outlive the SQS
	// retention period (4 days by default), the longest a message can still be redelivered.
	DedupeTTL time.Duration
	// AutoProvision creates the SNS/SQS resources at startup (local development only).
	AutoProvision bool
}

func Load() (Config, error) {
	var (
		c   Config
		err error
	)
	c.HTTPAddr = envx.String("HTTP_ADDR", ":8092")
	c.RedisAddr = envx.String("REDIS_ADDR", "localhost:6379")
	c.RedisPassword = envx.String("REDIS_PASSWORD", "")

	if c.RedisTLS, err = envx.Bool("REDIS_TLS", false); err != nil {
		return Config{}, err
	}
	if c.DedupeTTL, err = envx.PositiveDuration("DEDUPE_TTL", 7*24*time.Hour); err != nil {
		return Config{}, err
	}
	if c.AutoProvision, err = envx.Bool("EVENTS_AUTO_PROVISION", false); err != nil {
		return Config{}, err
	}
	return c, nil
}
