package main

import (
	"context"
	"crypto/tls"
	"log/slog"
	"os"
	"sync"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"micro.local/pkg/auth"
	"micro.local/pkg/events"
	"micro.local/pkg/httpx"
	"micro.local/pkg/logger"
	"micro.local/pkg/outbox"
	"micro.local/services/order/internal/api"
	"micro.local/services/order/internal/cache"
	"micro.local/services/order/internal/config"
	"micro.local/services/order/internal/service"
	"micro.local/services/order/internal/store"
)

func main() {
	log := logger.New("order")

	cfg, err := config.Load()
	if err != nil {
		log.Error("invalid configuration", "err", err)
		os.Exit(1)
	}

	if cfg.RunMigrations {
		if err := store.Migrate(cfg.DatabaseURL); err != nil {
			log.Error("migrations failed", "err", err)
			os.Exit(1)
		}
		log.Info("migrations applied")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	cancel()
	if err != nil {
		log.Error("postgres connect failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	redisOpts := &redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword}
	if cfg.RedisTLS {
		redisOpts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	rdb := redis.NewClient(redisOpts)
	defer rdb.Close()

	repo := store.NewPostgres(pool)
	svc := service.New(repo, cache.NewRedis(rdb), cfg.CacheTTL, log)

	// Background workers: the outbox relay publishes our events, the consumer settles
	// orders from inventory answers. A broker outage only delays them; the API keeps working.
	workersCtx, stopWorkers := context.WithCancel(context.Background())

	// Access tokens are checked against the keys of the identity provider, fetched on first
	// use, so the service starts even while the provider is still booting.
	verifier, err := auth.NewVerifier(workersCtx, cfg.Auth)
	if err != nil {
		log.Error("invalid auth configuration", "err", err)
		os.Exit(1)
	}

	var workers sync.WaitGroup
	if cfg.EventsEnabled {
		if err := startEventWorkers(workersCtx, &workers, cfg, pool, svc, log); err != nil {
			log.Error("events setup failed", "err", err)
			os.Exit(1)
		}
	} else {
		log.Warn("events disabled: no outbox relay and no consumer")
	}

	// Ready only when the database answers. Redis is a cache and SNS/SQS are reached through
	// the outbox and consumer, so none of them may take the pod out of rotation.
	mux := httpx.NewMux(pool.Ping)
	api.New(svc, auth.NewGuard(verifier, log), log).Register(mux)

	// CORS is outermost so that browser preflights, which carry no token, are answered
	// before authentication.
	handler := httpx.CORS(cfg.CORSAllowedOrigins)(httpx.SecureHeaders(mux))
	err = httpx.Run(cfg.HTTPAddr, handler, log)

	stopWorkers()
	workers.Wait()

	if err != nil {
		log.Error("server failed", "err", err)
		os.Exit(1)
	}
}

// startEventWorkers starts the outbox relay and the inventory-events consumer.
// Both stop when ctx is cancelled; wg lets the caller wait for them.
func startEventWorkers(ctx context.Context, wg *sync.WaitGroup, cfg config.Config, pool *pgxpool.Pool, svc *service.Service, log *slog.Logger) error {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return err
	}
	snsc, sqsc := sns.NewFromConfig(awsCfg), sqs.NewFromConfig(awsCfg)

	setupCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	queueURL, err := events.QueueURL(setupCtx, snsc, sqsc, events.OrderServiceInventoryEvents, cfg.AutoProvision)
	if err != nil {
		return err
	}

	var publisherOpts []events.PublisherOption
	if cfg.SNSTopicARNPrefix != "" {
		publisherOpts = append(publisherOpts, events.WithTopicARNPrefix(cfg.SNSTopicARNPrefix))
	}
	relay := outbox.NewRelay(outbox.NewPGStore(pool), events.NewSNSPublisher(snsc, publisherOpts...), log)
	consumer := events.NewConsumer(sqsc, queueURL, log)

	wg.Add(2)
	go func() {
		defer wg.Done()
		relay.Run(ctx)
	}()
	go func() {
		defer wg.Done()
		log.Info("inventory-events consumer started", "queue", events.OrderServiceInventoryEvents.Queue)
		_ = consumer.Run(ctx, svc.HandleInventoryEvent)
	}()
	return nil
}
