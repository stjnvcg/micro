package events

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

// Handler processes one event. Returning an error leaves the message on the queue:
// SQS redelivers it after the visibility timeout and, after maxReceiveCount
// attempts, moves it to the dead-letter queue. Handlers must therefore be idempotent.
type Handler func(ctx context.Context, e Envelope) error

type sqsAPI interface {
	ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, opts ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	DeleteMessage(ctx context.Context, in *sqs.DeleteMessageInput, opts ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
}

type Consumer struct {
	client   sqsAPI
	queueURL string
	log      *slog.Logger
	waitSecs int32
	maxMsgs  int32
	minBack  time.Duration
	maxBack  time.Duration
}

func NewConsumer(client *sqs.Client, queueURL string, log *slog.Logger) *Consumer {
	return newConsumer(client, queueURL, log)
}

func newConsumer(client sqsAPI, queueURL string, log *slog.Logger) *Consumer {
	return &Consumer{
		client:   client,
		queueURL: queueURL,
		log:      log,
		waitSecs: 20, // long polling: fewer empty receives, lower cost
		maxMsgs:  10,
		minBack:  time.Second,
		maxBack:  30 * time.Second,
	}
}

// Run polls the queue until ctx is cancelled, which is the only way it returns nil.
func (c *Consumer) Run(ctx context.Context, h Handler) error {
	backoff := c.minBack
	for ctx.Err() == nil {
		out, err := c.client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl:            aws.String(c.queueURL),
			MaxNumberOfMessages: c.maxMsgs,
			WaitTimeSeconds:     c.waitSecs,
		})
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			c.log.Error("sqs receive failed", "queue", c.queueURL, "err", err, "retry_in", backoff)
			if !sleep(ctx, backoff) {
				break
			}
			backoff = min(backoff*2, c.maxBack)
			continue
		}
		backoff = c.minBack

		for _, m := range out.Messages {
			c.handle(ctx, m, h)
		}
	}
	return nil
}

func (c *Consumer) handle(ctx context.Context, m sqstypes.Message, h Handler) {
	e, err := Decode([]byte(aws.ToString(m.Body)))
	if err != nil {
		// A message that can never be parsed would loop forever; leaving it lets the
		// redrive policy move it to the DLQ for inspection.
		c.log.Error("undecodable message left for the dead-letter queue", "message_id", aws.ToString(m.MessageId), "err", err)
		return
	}

	if err := h(ctx, e); err != nil {
		c.log.Warn("handler failed, message will be retried",
			"event_id", e.ID, "type", e.Type, "correlation_id", e.CorrelationID, "err", err)
		return
	}

	if _, err := c.client.DeleteMessage(ctx, &sqs.DeleteMessageInput{
		QueueUrl:      aws.String(c.queueURL),
		ReceiptHandle: m.ReceiptHandle,
	}); err != nil {
		// The event was handled; it will be redelivered and must be deduplicated by the handler.
		c.log.Warn("delete after success failed", "event_id", e.ID, "err", fmt.Errorf("sqs delete: %w", err))
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
