package events

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	snstypes "github.com/aws/aws-sdk-go-v2/service/sns/types"
)

// Message is an encoded event ready for the wire.
type Message struct {
	Body []byte
	// Type is sent as the event_type message attribute so subscribers can filter on it.
	Type string
}

// Publisher sends messages to a named topic.
type Publisher interface {
	Publish(ctx context.Context, topic string, msg Message) error
}

type snsAPI interface {
	CreateTopic(ctx context.Context, in *sns.CreateTopicInput, opts ...func(*sns.Options)) (*sns.CreateTopicOutput, error)
	Publish(ctx context.Context, in *sns.PublishInput, opts ...func(*sns.Options)) (*sns.PublishOutput, error)
}

// SNSPublisher publishes to SNS topics, resolving topic names to ARNs.
type SNSPublisher struct {
	client    snsAPI
	arnPrefix string

	mu   sync.Mutex
	arns map[string]string
}

// PublisherOption configures an SNSPublisher.
type PublisherOption func(*SNSPublisher)

// WithTopicARNPrefix builds topic ARNs as prefix+name (for example
// "arn:aws:sns:eu-north-1:123456789012:") instead of asking SNS for them. This is what runs in
// AWS: the topics are created by Terraform and the service role may then only publish to them,
// without the sns:CreateTopic permission that name resolution needs.
func WithTopicARNPrefix(prefix string) PublisherOption {
	return func(p *SNSPublisher) { p.arnPrefix = prefix }
}

func NewSNSPublisher(client *sns.Client, opts ...PublisherOption) *SNSPublisher {
	return newSNSPublisher(client, opts...)
}

func newSNSPublisher(client snsAPI, opts ...PublisherOption) *SNSPublisher {
	p := &SNSPublisher{client: client, arns: map[string]string{}}
	for _, o := range opts {
		o(p)
	}
	return p
}

func (p *SNSPublisher) Publish(ctx context.Context, topic string, msg Message) error {
	if len(msg.Body) == 0 {
		return errors.New("empty message body")
	}
	arn, err := p.topicARN(ctx, topic)
	if err != nil {
		return err
	}

	in := &sns.PublishInput{
		TopicArn: aws.String(arn),
		Message:  aws.String(string(msg.Body)),
	}
	if msg.Type != "" {
		in.MessageAttributes = map[string]snstypes.MessageAttributeValue{
			"event_type": {DataType: aws.String("String"), StringValue: aws.String(msg.Type)},
		}
	}
	if _, err := p.client.Publish(ctx, in); err != nil {
		return fmt.Errorf("sns publish to %s: %w", topic, err)
	}
	return nil
}

// topicARN resolves a topic name. Without a configured prefix it relies on CreateTopic being
// idempotent, so it also works when the topic exists (it needs sns:CreateTopic on that topic).
func (p *SNSPublisher) topicARN(ctx context.Context, topic string) (string, error) {
	if p.arnPrefix != "" {
		return p.arnPrefix + topic, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if arn, ok := p.arns[topic]; ok {
		return arn, nil
	}
	out, err := p.client.CreateTopic(ctx, &sns.CreateTopicInput{Name: aws.String(topic)})
	if err != nil {
		return "", fmt.Errorf("resolve topic %s: %w", topic, err)
	}
	p.arns[topic] = aws.ToString(out.TopicArn)
	return p.arns[topic], nil
}
