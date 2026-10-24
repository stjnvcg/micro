package events

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
)

type fakeSNS struct {
	createCalls int
	createErr   error
	published   []*sns.PublishInput
}

func (f *fakeSNS) CreateTopic(_ context.Context, in *sns.CreateTopicInput, _ ...func(*sns.Options)) (*sns.CreateTopicOutput, error) {
	f.createCalls++
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &sns.CreateTopicOutput{TopicArn: aws.String("arn:aws:sns:eu-north-1:111111111111:" + aws.ToString(in.Name))}, nil
}

func (f *fakeSNS) Publish(_ context.Context, in *sns.PublishInput, _ ...func(*sns.Options)) (*sns.PublishOutput, error) {
	f.published = append(f.published, in)
	return &sns.PublishOutput{}, nil
}

func TestPublishResolvesTheTopicOnceAndCachesIt(t *testing.T) {
	f := &fakeSNS{}
	p := newSNSPublisher(f)

	for i := 0; i < 3; i++ {
		if err := p.Publish(context.Background(), "order-events", Message{Body: []byte(`{}`), Type: "order.created"}); err != nil {
			t.Fatal(err)
		}
	}
	if f.createCalls != 1 {
		t.Fatalf("CreateTopic called %d times, want 1 (the ARN is cached)", f.createCalls)
	}
	if got := aws.ToString(f.published[0].TopicArn); got != "arn:aws:sns:eu-north-1:111111111111:order-events" {
		t.Errorf("published to %s", got)
	}
	if got := aws.ToString(f.published[0].MessageAttributes["event_type"].StringValue); got != "order.created" {
		t.Errorf("event_type attribute = %q", got)
	}
}

// In AWS the service role has no sns:CreateTopic: the ARN must be built, never looked up.
func TestPublishWithAnARNPrefixNeverCallsCreateTopic(t *testing.T) {
	f := &fakeSNS{createErr: errors.New("AccessDenied: not authorized to perform sns:CreateTopic")}
	p := newSNSPublisher(f, WithTopicARNPrefix("arn:aws:sns:eu-north-1:222222222222:"))

	if err := p.Publish(context.Background(), "inventory-events", Message{Body: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if f.createCalls != 0 {
		t.Fatalf("CreateTopic called %d times, want 0", f.createCalls)
	}
	if got := aws.ToString(f.published[0].TopicArn); got != "arn:aws:sns:eu-north-1:222222222222:inventory-events" {
		t.Errorf("published to %s", got)
	}
	if f.published[0].MessageAttributes != nil {
		t.Errorf("no event type given, so no attribute expected: %v", f.published[0].MessageAttributes)
	}
}

func TestPublishReportsResolutionFailures(t *testing.T) {
	p := newSNSPublisher(&fakeSNS{createErr: errors.New("boom")})
	if err := p.Publish(context.Background(), "t", Message{Body: []byte(`{}`)}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestPublishRejectsEmptyBodies(t *testing.T) {
	f := &fakeSNS{}
	if err := newSNSPublisher(f).Publish(context.Background(), "t", Message{}); err == nil || len(f.published) != 0 {
		t.Fatalf("an empty message must be refused before reaching SNS: %v", err)
	}
}
