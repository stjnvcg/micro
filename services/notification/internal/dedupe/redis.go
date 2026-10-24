// Package dedupe makes event handling idempotent by remembering which event ids were handled.
package dedupe

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis remembers event ids for a limited time. SQS redelivers a message at most for
// its retention period, so the TTL only has to outlive that window.
type Redis struct {
	client *redis.Client
	ttl    time.Duration
}

func NewRedis(client *redis.Client, ttl time.Duration) *Redis {
	return &Redis{client: client, ttl: ttl}
}

func key(eventID string) string { return "notification:event:" + eventID }

// Claim marks the event as being handled. It returns false when another delivery
// already claimed it, in which case the caller must skip the event.
func (r *Redis) Claim(ctx context.Context, eventID string) (bool, error) {
	return r.client.SetNX(ctx, key(eventID), "1", r.ttl).Result()
}

// Release gives the claim back after a failed attempt, so that the retry is not mistaken
// for a duplicate.
func (r *Redis) Release(ctx context.Context, eventID string) error {
	return r.client.Del(ctx, key(eventID)).Err()
}

// Ping is used by the readiness probe.
func (r *Redis) Ping(ctx context.Context) error { return r.client.Ping(ctx).Err() }
