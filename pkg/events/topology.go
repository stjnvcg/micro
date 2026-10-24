package events

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

// Subscription connects a topic to the queue of one consuming service.
type Subscription struct {
	Topic string
	Queue string
}

// The queue of each consumer. Each queue also has a "<name>-dlq" dead-letter queue.
var (
	OrderServiceInventoryEvents    = Subscription{Topic: TopicInventoryEvents, Queue: "order-service-inventory-events"}
	InventoryServiceOrderEvents    = Subscription{Topic: TopicOrderEvents, Queue: "inventory-service-order-events"}
	NotificationServiceOrderEvents = Subscription{Topic: TopicOrderEvents, Queue: "notification-service-order-events"}
)

// Topology is every subscription in the system. `task provision` creates all of them
// locally; Terraform mirrors this list in AWS.
var Topology = []Subscription{
	OrderServiceInventoryEvents,
	InventoryServiceOrderEvents,
	NotificationServiceOrderEvents,
}

// QueueURL returns the URL of the subscription's queue. With provision it creates the
// topic, queue, DLQ and subscription first (local development); without it the queue
// must already exist (AWS, where Terraform owns the infrastructure).
func QueueURL(ctx context.Context, snsc *sns.Client, sqsc *sqs.Client, sub Subscription, provision bool) (string, error) {
	if provision {
		return EnsureSubscription(ctx, snsc, sqsc, sub.Topic, sub.Queue)
	}
	out, err := sqsc.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(sub.Queue)})
	if err != nil {
		return "", fmt.Errorf("queue %s does not exist (run `task provision` locally, or apply Terraform): %w", sub.Queue, err)
	}
	return aws.ToString(out.QueueUrl), nil
}
