package events

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

const (
	// MaxReceiveCount is how many times SQS delivers a message before moving it to the DLQ.
	MaxReceiveCount = 5
	// VisibilityTimeoutSecs is how long a received message stays hidden while a handler works on it.
	VisibilityTimeoutSecs = 30
)

// EnsureSubscription makes sure topic -> queue (with a dead-letter queue) exists and
// returns the queue URL. Every call is idempotent.
//
// Use it for local development (LocalStack) and tests. In AWS the same resources are
// created by Terraform so that services need no create permissions.
//
// Caveat: SNS drops messages published while a topic has no subscriptions, so the
// subscribing service must be provisioned before the producer starts publishing.
func EnsureSubscription(ctx context.Context, snsc *sns.Client, sqsc *sqs.Client, topic, queue string) (string, error) {
	topicOut, err := snsc.CreateTopic(ctx, &sns.CreateTopicInput{Name: aws.String(topic)})
	if err != nil {
		return "", fmt.Errorf("create topic %s: %w", topic, err)
	}
	topicARN := aws.ToString(topicOut.TopicArn)

	_, dlqARN, err := ensureQueue(ctx, sqsc, queue+"-dlq", nil)
	if err != nil {
		return "", err
	}

	redrive, err := json.Marshal(map[string]any{"deadLetterTargetArn": dlqARN, "maxReceiveCount": MaxReceiveCount})
	if err != nil {
		return "", err
	}
	queueURL, queueARN, err := ensureQueue(ctx, sqsc, queue, map[string]string{
		string(sqstypes.QueueAttributeNameRedrivePolicy):                 string(redrive),
		string(sqstypes.QueueAttributeNameVisibilityTimeout):             strconv.Itoa(VisibilityTimeoutSecs),
		string(sqstypes.QueueAttributeNameReceiveMessageWaitTimeSeconds): "20",
	})
	if err != nil {
		return "", err
	}

	// Only this topic may send to the queue.
	policy, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{{
			"Effect":    "Allow",
			"Principal": map[string]string{"Service": "sns.amazonaws.com"},
			"Action":    "sqs:SendMessage",
			"Resource":  queueARN,
			"Condition": map[string]any{"ArnEquals": map[string]string{"aws:SourceArn": topicARN}},
		}},
	})
	if err != nil {
		return "", err
	}
	if _, err := sqsc.SetQueueAttributes(ctx, &sqs.SetQueueAttributesInput{
		QueueUrl:   aws.String(queueURL),
		Attributes: map[string]string{string(sqstypes.QueueAttributeNamePolicy): string(policy)},
	}); err != nil {
		return "", fmt.Errorf("set policy on %s: %w", queue, err)
	}

	// Raw delivery: the SQS body is the envelope itself, not an SNS notification wrapper.
	if _, err := snsc.Subscribe(ctx, &sns.SubscribeInput{
		TopicArn:   aws.String(topicARN),
		Protocol:   aws.String("sqs"),
		Endpoint:   aws.String(queueARN),
		Attributes: map[string]string{"RawMessageDelivery": "true"},
	}); err != nil {
		return "", fmt.Errorf("subscribe %s to %s: %w", queue, topic, err)
	}
	return queueURL, nil
}

func ensureQueue(ctx context.Context, c *sqs.Client, name string, attrs map[string]string) (url, arn string, err error) {
	out, err := c.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String(name), Attributes: attrs})
	if err != nil {
		return "", "", fmt.Errorf("create queue %s: %w", name, err)
	}
	url = aws.ToString(out.QueueUrl)

	a, err := c.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl:       aws.String(url),
		AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameQueueArn},
	})
	if err != nil {
		return "", "", fmt.Errorf("get arn of %s: %w", name, err)
	}
	return url, a.Attributes[string(sqstypes.QueueAttributeNameQueueArn)], nil
}
