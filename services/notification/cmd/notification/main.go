package main

import (
	"context"
	"crypto/tls"
	"os"
	"sync"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/redis/go-redis/v9"

	"micro.local/pkg/events"
	"micro.local/pkg/httpx"
	"micro.local/pkg/logger"
	"micro.local/services/notification/internal/config"
	"micro.local/services/notification/internal/dedupe"
	"micro.local/services/notification/internal/notifier"
	"micro.local/services/notification/internal/service"
)

func main() {
	log := logger.New("notification")

	cfg, err := config.Load()
	if err != nil {
		log.Error("invalid configuration", "err", err)
		os.Exit(1)
	}

	redisOpts := &redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword}
	if cfg.RedisTLS {
		redisOpts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	rdb := redis.NewClient(redisOpts)
	defer rdb.Close()
	deduper := dedupe.NewRedis(rdb, cfg.DedupeTTL)

	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background())
	if err != nil {
		log.Error("aws config failed", "err", err)
		os.Exit(1)
	}
	snsc, sqsc := sns.NewFromConfig(awsCfg), sqs.NewFromConfig(awsCfg)

	setupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	queueURL, err := events.QueueURL(setupCtx, snsc, sqsc, events.NotificationServiceOrderEvents, cfg.AutoProvision)
	cancel()
	if err != nil {
		log.Error("events setup failed", "err", err)
		os.Exit(1)
	}

	svc := service.New(notifier.NewLog(log), deduper, log)
	consumer := events.NewConsumer(sqsc, queueURL, log)

	workersCtx, stopWorkers := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		log.Info("order-events consumer started", "queue", events.NotificationServiceOrderEvents.Queue)
		_ = consumer.Run(workersCtx, svc.HandleOrderEvent)
	}()

	// Ready only while Redis answers: without it events cannot be deduplicated.
	err = httpx.Run(cfg.HTTPAddr, httpx.NewMux(deduper.Ping), log)

	stopWorkers()
	workers.Wait()

	if err != nil {
		log.Error("server failed", "err", err)
		os.Exit(1)
	}
}
