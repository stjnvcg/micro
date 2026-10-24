// Command topology prints events.Topology as JSON. Terraform reads that file to create the
// same topics, queues and subscriptions in AWS, so that the code is the single source of truth
// and the infrastructure cannot silently drift from it. CI fails if the committed file is stale.
//
//	go run ./pkg/cmd/topology > deploy/terraform/topology.json
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"micro.local/pkg/events"
)

type subscription struct {
	Topic string `json:"topic"`
	Queue string `json:"queue"`
}

type topology struct {
	// Topics are the SNS topics (one per producing service).
	Topics []string `json:"topics"`
	// Subscriptions connect a topic to the queue of one consuming service.
	Subscriptions []subscription `json:"subscriptions"`
	// MaxReceiveCount is how often SQS delivers a message before it moves to the dead-letter queue.
	MaxReceiveCount int `json:"max_receive_count"`
	// VisibilityTimeoutSeconds is how long a received message stays hidden from other consumers.
	VisibilityTimeoutSeconds int `json:"visibility_timeout_seconds"`
}

func main() {
	t := topology{
		Topics:                   []string{},
		Subscriptions:            []subscription{},
		MaxReceiveCount:          events.MaxReceiveCount,
		VisibilityTimeoutSeconds: events.VisibilityTimeoutSecs,
	}
	seen := map[string]bool{}
	for _, s := range events.Topology {
		if !seen[s.Topic] {
			seen[s.Topic] = true
			t.Topics = append(t.Topics, s.Topic)
		}
		t.Subscriptions = append(t.Subscriptions, subscription{Topic: s.Topic, Queue: s.Queue})
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(t); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
