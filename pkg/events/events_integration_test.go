//go:build integration

package events

import (
	"context"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/google/uuid"
)

// Needs LocalStack: set AWS_ENDPOINT_URL (e.g. http://localhost:4566) and run with `-tags integration`.
func newClients(t *testing.T) (*sns.Client, *sqs.Client) {
	t.Helper()
	if os.Getenv("AWS_ENDPOINT_URL") == "" {
		t.Skip("AWS_ENDPOINT_URL not set")
	}
	cfg, err := config.LoadDefaultConfig(context.Background(),
		config.WithRegion("eu-north-1"),
		config.WithCredentialsProvider(aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		})),
	)
	if err != nil {
		t.Fatal(err)
	}
	return sns.NewFromConfig(cfg), sqs.NewFromConfig(cfg)
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestPublishReachesSubscribedQueue(t *testing.T) {
	snsc, sqsc := newClients(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	suffix := uuid.NewString()[:8]
	topic, queue := "test-topic-"+suffix, "test-queue-"+suffix

	queueURL, err := EnsureSubscription(ctx, snsc, sqsc, topic, queue)
	if err != nil {
		t.Fatal(err)
	}
	// Idempotent: a second call must succeed and return the same queue.
	again, err := EnsureSubscription(ctx, snsc, sqsc, topic, queue)
	if err != nil || again != queueURL {
		t.Fatalf("second EnsureSubscription: %q, %v", again, err)
	}

	env, err := New(WithCorrelationID(ctx, "corr-it"), TypeOrderCreated, "it", OrderCreated{OrderID: "o-1", UserID: "u-1"})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := env.Encode()
	if err := NewSNSPublisher(snsc).Publish(ctx, topic, Message{Body: body, Type: env.Type}); err != nil {
		t.Fatal(err)
	}

	got := make(chan Envelope, 1)
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_ = NewConsumer(sqsc, queueURL, discard()).Run(runCtx, func(_ context.Context, e Envelope) error {
			got <- e
			return nil
		})
	}()

	select {
	case e := <-got:
		if e.ID != env.ID || e.Type != TypeOrderCreated || e.CorrelationID != "corr-it" {
			t.Fatalf("received %+v, sent %+v", e, env)
		}
		var data OrderCreated
		if err := e.DataAs(&data); err != nil || data.OrderID != "o-1" {
			t.Fatalf("payload: %+v, %v", data, err)
		}
	case <-ctx.Done():
		t.Fatal("event never arrived")
	}
}

func TestFailingMessageMovesToDeadLetterQueue(t *testing.T) {
	snsc, sqsc := newClients(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	suffix := uuid.NewString()[:8]
	topic, queue := "test-dlq-topic-"+suffix, "test-dlq-queue-"+suffix
	queueURL, err := EnsureSubscription(ctx, snsc, sqsc, topic, queue)
	if err != nil {
		t.Fatal(err)
	}
	// Shorten the visibility timeout so redeliveries happen within the test.
	if _, err := sqsc.SetQueueAttributes(ctx, &sqs.SetQueueAttributesInput{
		QueueUrl:   aws.String(queueURL),
		Attributes: map[string]string{string(sqstypes.QueueAttributeNameVisibilityTimeout): "1"},
	}); err != nil {
		t.Fatal(err)
	}

	env, _ := New(ctx, "poison.test", "it", map[string]string{"k": "v"})
	body, _ := env.Encode()
	if err := NewSNSPublisher(snsc).Publish(ctx, topic, Message{Body: body, Type: env.Type}); err != nil {
		t.Fatal(err)
	}

	var attempts atomic.Int32
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_ = NewConsumer(sqsc, queueURL, discard()).Run(runCtx, func(context.Context, Envelope) error {
			attempts.Add(1)
			return context.DeadlineExceeded // always fails
		})
	}()

	dlqURL, err := sqsc.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(queue + "-dlq")})
	if err != nil {
		t.Fatal(err)
	}
	for ctx.Err() == nil {
		out, err := sqsc.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl: dlqURL.QueueUrl, WaitTimeSeconds: 2, MaxNumberOfMessages: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Messages) == 1 {
			e, err := Decode([]byte(aws.ToString(out.Messages[0].Body)))
			if err != nil || e.ID != env.ID {
				t.Fatalf("DLQ holds %+v (%v), want event %s", e, err, env.ID)
			}
			if n := attempts.Load(); n < MaxReceiveCount {
				t.Errorf("handler ran %d times before the DLQ, want at least %d", n, MaxReceiveCount)
			}
			return
		}
	}
	t.Fatalf("message never reached the DLQ (handler attempts: %d)", attempts.Load())
}
