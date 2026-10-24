package events

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

// fakeSQS serves queued batches, then blocks like a long poll until the test ends.
type fakeSQS struct {
	mu      sync.Mutex
	batches [][]sqstypes.Message
	recvErr []error // returned first, one per call
	deleted []string
	calls   int
	done    chan struct{} // closed when every batch has been handed out
}

func newFakeSQS(batches ...[]sqstypes.Message) *fakeSQS {
	return &fakeSQS{batches: batches, done: make(chan struct{})}
}

func (f *fakeSQS) ReceiveMessage(ctx context.Context, _ *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	f.mu.Lock()
	f.calls++
	if len(f.recvErr) > 0 {
		err := f.recvErr[0]
		f.recvErr = f.recvErr[1:]
		f.mu.Unlock()
		return nil, err
	}
	if len(f.batches) > 0 {
		b := f.batches[0]
		f.batches = f.batches[1:]
		f.mu.Unlock()
		return &sqs.ReceiveMessageOutput{Messages: b}, nil
	}
	select {
	case <-f.done:
	default:
		close(f.done)
	}
	f.mu.Unlock()

	<-ctx.Done() // emulate an empty long poll
	return nil, ctx.Err()
}

func (f *fakeSQS) DeleteMessage(_ context.Context, in *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, aws.ToString(in.ReceiptHandle))
	return &sqs.DeleteMessageOutput{}, nil
}

func msg(t *testing.T, receipt, id string) sqstypes.Message {
	t.Helper()
	e := Envelope{ID: id, Type: "t", Source: "s", Data: []byte(`{}`)}
	body, err := e.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return sqstypes.Message{Body: aws.String(string(body)), ReceiptHandle: aws.String(receipt), MessageId: aws.String(receipt)}
}

func runUntilDrained(t *testing.T, f *fakeSQS, h Handler) {
	t.Helper()
	c := newConsumer(f, "http://queue", slog.New(slog.DiscardHandler))
	c.minBack, c.maxBack = time.Millisecond, 5*time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	errc := make(chan error, 1)
	go func() { errc <- c.Run(ctx, h) }()

	select {
	case <-f.done:
	case <-ctx.Done():
		t.Fatal("consumer did not drain the queue in time")
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("Run returned %v on cancellation, want nil", err)
	}
}

func TestSuccessfulMessagesAreDeleted(t *testing.T) {
	f := newFakeSQS([]sqstypes.Message{msg(t, "r1", "e1"), msg(t, "r2", "e2")})

	var seen []string
	runUntilDrained(t, f, func(_ context.Context, e Envelope) error {
		seen = append(seen, e.ID)
		return nil
	})

	if len(seen) != 2 || seen[0] != "e1" || seen[1] != "e2" {
		t.Fatalf("handled %v, want [e1 e2] in order", seen)
	}
	if len(f.deleted) != 2 {
		t.Fatalf("deleted %v, want both messages", f.deleted)
	}
}

func TestFailedMessagesAreNotDeleted(t *testing.T) {
	f := newFakeSQS([]sqstypes.Message{msg(t, "bad", "e1"), msg(t, "good", "e2")})

	runUntilDrained(t, f, func(_ context.Context, e Envelope) error {
		if e.ID == "e1" {
			return errors.New("boom")
		}
		return nil
	})

	if len(f.deleted) != 1 || f.deleted[0] != "good" {
		t.Fatalf("deleted %v, want only the successful message; the failed one must stay for retry/DLQ", f.deleted)
	}
}

func TestUndecodableMessagesAreNotHandledOrDeleted(t *testing.T) {
	poison := sqstypes.Message{Body: aws.String("{not json"), ReceiptHandle: aws.String("poison")}
	f := newFakeSQS([]sqstypes.Message{poison, msg(t, "ok", "e1")})

	handled := 0
	runUntilDrained(t, f, func(context.Context, Envelope) error { handled++; return nil })

	if handled != 1 {
		t.Fatalf("handler ran %d times, want 1 (poison message skipped)", handled)
	}
	if len(f.deleted) != 1 || f.deleted[0] != "ok" {
		t.Fatalf("deleted %v; the poison message must be left for the DLQ", f.deleted)
	}
}

func TestReceiveErrorsAreRetried(t *testing.T) {
	f := newFakeSQS([]sqstypes.Message{msg(t, "r1", "e1")})
	f.recvErr = []error{errors.New("throttled"), errors.New("network")}

	handled := 0
	runUntilDrained(t, f, func(context.Context, Envelope) error { handled++; return nil })

	if handled != 1 || len(f.deleted) != 1 {
		t.Fatalf("handled=%d deleted=%v; the consumer must recover after receive errors", handled, f.deleted)
	}
	if f.calls < 4 {
		t.Fatalf("receive called %d times, want at least 4 (2 errors, 1 batch, 1 empty poll)", f.calls)
	}
}

func TestRunStopsOnCancelledContext(t *testing.T) {
	f := newFakeSQS()
	c := newConsumer(f, "http://queue", slog.New(slog.DiscardHandler))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Run(ctx, func(context.Context, Envelope) error { return nil }); err != nil {
		t.Fatalf("got %v, want nil", err)
	}
	if f.calls != 0 {
		t.Fatalf("receive called %d times on a cancelled context, want 0", f.calls)
	}
}
