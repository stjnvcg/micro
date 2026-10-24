// Command provision creates every topic, queue, dead-letter queue and subscription of
// events.Topology. It is for local development against LocalStack; in AWS the same
// infrastructure comes from Terraform.
//
// Run it before starting the services: SNS drops events published while a topic has
// no subscriptions.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"micro.local/pkg/events"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "aws config:", err)
		os.Exit(1)
	}
	snsc, sqsc := sns.NewFromConfig(cfg), sqs.NewFromConfig(cfg)

	for _, sub := range events.Topology {
		url, err := events.EnsureSubscription(ctx, snsc, sqsc, sub.Topic, sub.Queue)
		if err != nil {
			fmt.Fprintf(os.Stderr, "provision %s -> %s: %v\n", sub.Topic, sub.Queue, err)
			os.Exit(1)
		}
		fmt.Printf("%-18s -> %-34s %s\n", sub.Topic, sub.Queue, url)
	}
}
