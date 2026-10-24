//go:build integration

package service_test

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"micro.local/pkg/events"
	"micro.local/pkg/outbox"
	"micro.local/services/order/internal/domain"
	"micro.local/services/order/internal/service"
	"micro.local/services/order/internal/store"
)

// End to end through Postgres, SNS and SQS:
//
//	service -> outbox -> relay -> SNS -> SQS -> consumer      (order events)
//	inventory event -> SQS -> consumer -> service -> outbox   (saga answer)
//
// Needs Postgres (TEST_DATABASE_URL) and LocalStack (AWS_ENDPOINT_URL); run with `-tags integration -p 1`.

type noCache struct{}

func (noCache) Get(context.Context, string) ([]byte, bool, error)        { return nil, false, nil }
func (noCache) Set(context.Context, string, []byte, time.Duration) error { return nil }
func (noCache) Delete(context.Context, string) error                     { return nil }

type env struct {
	ctx    context.Context
	pool   *pgxpool.Pool
	svc    *service.Service
	snsc   *sns.Client
	sqsc   *sqs.Client
	log    *slog.Logger
	orders chan events.Envelope // order-events seen by this test's own queue
}

func setup(t *testing.T) *env {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" || os.Getenv("AWS_ENDPOINT_URL") == "" {
		t.Skip("TEST_DATABASE_URL and AWS_ENDPOINT_URL must be set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)

	log := slog.New(slog.DiscardHandler)
	if os.Getenv("TEST_VERBOSE_LOGS") != "" {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}

	if err := store.Migrate(dbURL); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	repo := store.NewPostgres(pool)

	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion("eu-north-1"),
		config.WithCredentialsProvider(aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	snsc, sqsc := sns.NewFromConfig(cfg), sqs.NewFromConfig(cfg)

	// Our own queue on order-events plays the role of every downstream consumer. It must
	// exist before the producer publishes: SNS drops events nobody is subscribed to.
	ordersQueue, err := events.EnsureSubscription(ctx, snsc, sqsc, events.TopicOrderEvents, "it-orders-"+uuid.NewString()[:8])
	if err != nil {
		t.Fatal(err)
	}

	relay := outbox.NewRelay(outbox.NewPGStore(pool), events.NewSNSPublisher(snsc), log)
	relay.PollInterval = 50 * time.Millisecond
	go relay.Run(ctx)

	orders := make(chan events.Envelope, 50)
	go func() {
		_ = events.NewConsumer(sqsc, ordersQueue, log).Run(ctx, func(_ context.Context, e events.Envelope) error {
			orders <- e
			return nil
		})
	}()

	return &env{ctx: ctx, pool: pool, svc: service.New(repo, noCache{}, time.Minute, log), snsc: snsc, sqsc: sqsc, log: log, orders: orders}
}

// waitOrderEvent returns the next order event of the given type for orderID, skipping
// events of other orders (the topic is shared with other test runs).
func (e *env) waitOrderEvent(t *testing.T, eventType, orderID string) events.Envelope {
	t.Helper()
	for {
		select {
		case ev := <-e.orders:
			var probe struct {
				OrderID string `json:"order_id"`
			}
			if err := ev.DataAs(&probe); err == nil && probe.OrderID == orderID && ev.Type == eventType {
				return ev
			}
		case <-e.ctx.Done():
			t.Fatalf("%s for order %s never arrived", eventType, orderID)
		}
	}
}

func (e *env) newOrder(t *testing.T, user, correlationID string) domain.Order {
	t.Helper()
	ctx := events.WithCorrelationID(e.ctx, correlationID)
	o, err := e.svc.Create(ctx, user, []domain.Item{{ProductID: "p1", Quantity: 3, UnitPriceCents: 200}})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestOrderEventsReachSubscriber(t *testing.T) {
	e := setup(t)
	user, corr := uuid.NewString(), "corr-"+uuid.NewString()[:8]
	o := e.newOrder(t, user, corr)

	created := e.waitOrderEvent(t, events.TypeOrderCreated, o.ID)
	var cd events.OrderCreated
	if err := created.DataAs(&cd); err != nil {
		t.Fatal(err)
	}
	if cd.UserID != user || cd.TotalCents != 600 || len(cd.Items) != 1 || cd.Items[0].Quantity != 3 {
		t.Fatalf("unexpected order.created payload: %+v", cd)
	}
	if created.CorrelationID != corr || created.Source != "order-service" {
		t.Fatalf("unexpected envelope metadata: %+v", created)
	}

	if _, err := e.svc.Cancel(e.ctx, o.ID, user); err != nil {
		t.Fatal(err)
	}
	cancelled := e.waitOrderEvent(t, events.TypeOrderCancelled, o.ID)
	var cc events.OrderCancelled
	if err := cancelled.DataAs(&cc); err != nil || cc.UserID != user {
		t.Fatalf("unexpected order.cancelled payload: %+v, %v", cc, err)
	}

	// Once published, nothing is left to send for this order.
	for e.ctx.Err() == nil {
		var pending int
		if err := e.pool.QueryRow(e.ctx,
			`SELECT count(*) FROM outbox WHERE published_at IS NULL AND body LIKE '%' || $1 || '%'`, o.ID,
		).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("events were delivered but never marked as published")
}

// The order service consumes inventory-events and settles the order.
func TestInventoryAnswerSettlesOrder(t *testing.T) {
	e := setup(t)

	// This test's own queue on inventory-events stands in for the order service's queue.
	queue, err := events.EnsureSubscription(e.ctx, e.snsc, e.sqsc, events.TopicInventoryEvents, "it-inventory-"+uuid.NewString()[:8])
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = events.NewConsumer(e.sqsc, queue, e.log).Run(e.ctx, e.svc.HandleInventoryEvent)
	}()
	pub := events.NewSNSPublisher(e.snsc)

	publish := func(eventType, corr string, data any) {
		t.Helper()
		env, err := events.New(events.WithCorrelationID(e.ctx, corr), eventType, "inventory-service", data)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := env.Encode()
		if err := pub.Publish(e.ctx, events.TopicInventoryEvents, events.Message{Body: body, Type: eventType}); err != nil {
			t.Fatal(err)
		}
	}
	waitStatus := func(user, id string, want domain.Status) {
		t.Helper()
		for e.ctx.Err() == nil {
			if o, err := e.svc.Get(e.ctx, id, user); err == nil && o.Status == want {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("order %s never became %s", id, want)
	}

	// Stock reserved -> CONFIRMED, and order.confirmed is published.
	user := uuid.NewString()
	confirmed := e.newOrder(t, user, "")
	publish(events.TypeInventoryReserved, "corr-ok", events.InventoryReserved{OrderID: confirmed.ID})
	waitStatus(user, confirmed.ID, domain.StatusConfirmed)
	ev := e.waitOrderEvent(t, events.TypeOrderConfirmed, confirmed.ID)
	if ev.CorrelationID != "corr-ok" {
		t.Errorf("order.confirmed correlation id = %q, want the one of the inventory answer", ev.CorrelationID)
	}

	// Duplicate delivery of the same answer changes nothing.
	publish(events.TypeInventoryReserved, "", events.InventoryReserved{OrderID: confirmed.ID})

	// No stock -> REJECTED with the reason, and order.rejected is published.
	rejectedUser := uuid.NewString()
	rejected := e.newOrder(t, rejectedUser, "")
	publish(events.TypeInventoryRejected, "", events.InventoryRejected{OrderID: rejected.ID, ProductID: "p1", Reason: "insufficient stock for p1"})
	waitStatus(rejectedUser, rejected.ID, domain.StatusRejected)
	ev = e.waitOrderEvent(t, events.TypeOrderRejected, rejected.ID)
	var rd events.OrderRejected
	if err := ev.DataAs(&rd); err != nil || rd.Reason != "insufficient stock for p1" || rd.UserID != rejectedUser {
		t.Fatalf("unexpected order.rejected payload: %+v, %v", rd, err)
	}

	if o, _ := e.svc.Get(e.ctx, confirmed.ID, user); o.Status != domain.StatusConfirmed {
		t.Fatalf("the duplicate answer changed the order to %s", o.Status)
	}
}
