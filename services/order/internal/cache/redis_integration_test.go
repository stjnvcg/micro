//go:build integration

package cache

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Needs a real Redis: set TEST_REDIS_ADDR (e.g. localhost:6379) and run with `-tags integration`.
func newTestCache(t *testing.T) *Redis {
	t.Helper()
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR not set")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = client.Close() })

	c := NewRedis(client)
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("redis not reachable at %s: %v", addr, err)
	}
	return c
}

func TestRedisRoundTrip(t *testing.T) {
	c, ctx := newTestCache(t), context.Background()
	key := "test:" + uuid.NewString()

	if _, ok, err := c.Get(ctx, key); err != nil || ok {
		t.Fatalf("missing key: ok=%v err=%v, want a clean miss", ok, err)
	}

	if err := c.Set(ctx, key, []byte("hello"), time.Minute); err != nil {
		t.Fatal(err)
	}
	v, ok, err := c.Get(ctx, key)
	if err != nil || !ok || string(v) != "hello" {
		t.Fatalf("got %q ok=%v err=%v", v, ok, err)
	}

	if err := c.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := c.Get(ctx, key); ok {
		t.Fatal("key still present after delete")
	}
	if err := c.Delete(ctx, key); err != nil {
		t.Fatalf("deleting a missing key must not fail: %v", err)
	}
}

func TestRedisTTLExpires(t *testing.T) {
	c, ctx := newTestCache(t), context.Background()
	key := "test:" + uuid.NewString()

	if err := c.Set(ctx, key, []byte("x"), 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if _, ok, _ := c.Get(ctx, key); ok {
		t.Fatal("entry should have expired")
	}
}
