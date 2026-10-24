//go:build integration

package dedupe

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Needs Redis: set TEST_REDIS_ADDR and run with `-tags integration`.
func newTestDeduper(t *testing.T, ttl time.Duration) *Redis {
	t.Helper()
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR not set")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = client.Close() })

	d := NewRedis(client, ttl)
	if err := d.Ping(context.Background()); err != nil {
		t.Fatalf("redis not reachable at %s: %v", addr, err)
	}
	return d
}

func TestClaimIsExclusive(t *testing.T) {
	d, ctx := newTestDeduper(t, time.Minute), context.Background()
	id := uuid.NewString()

	if ok, err := d.Claim(ctx, id); err != nil || !ok {
		t.Fatalf("first claim = %v, %v; want true", ok, err)
	}
	if ok, err := d.Claim(ctx, id); err != nil || ok {
		t.Fatalf("second claim = %v, %v; want false", ok, err)
	}
	if ok, err := d.Claim(ctx, uuid.NewString()); err != nil || !ok {
		t.Fatalf("a different event must be claimable, got %v, %v", ok, err)
	}
}

func TestConcurrentClaimsHaveOneWinner(t *testing.T) {
	d := newTestDeduper(t, time.Minute)
	id := uuid.NewString()

	var wg sync.WaitGroup
	var mu sync.Mutex
	winners := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, err := d.Claim(context.Background(), id); err == nil && ok {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if winners != 1 {
		t.Fatalf("%d concurrent claims won, want exactly 1", winners)
	}
}

func TestReleaseAllowsANewClaim(t *testing.T) {
	d, ctx := newTestDeduper(t, time.Minute), context.Background()
	id := uuid.NewString()

	if ok, _ := d.Claim(ctx, id); !ok {
		t.Fatal("first claim failed")
	}
	if err := d.Release(ctx, id); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.Claim(ctx, id); err != nil || !ok {
		t.Fatalf("claim after release = %v, %v; want true", ok, err)
	}
	if err := d.Release(ctx, uuid.NewString()); err != nil {
		t.Fatalf("releasing an unknown claim must not fail: %v", err)
	}
}

func TestClaimExpires(t *testing.T) {
	d, ctx := newTestDeduper(t, 200*time.Millisecond), context.Background()
	id := uuid.NewString()

	if ok, _ := d.Claim(ctx, id); !ok {
		t.Fatal("first claim failed")
	}
	time.Sleep(400 * time.Millisecond)
	if ok, err := d.Claim(ctx, id); err != nil || !ok {
		t.Fatalf("claim after expiry = %v, %v; want true", ok, err)
	}
}
