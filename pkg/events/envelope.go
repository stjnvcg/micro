// Package events defines the event contract shared by all services and the
// SNS publisher / SQS consumer that move events between them.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Envelope wraps every event with the metadata consumers need for tracing and idempotency.
type Envelope struct {
	// ID is unique per event. Consumers use it to discard duplicate deliveries.
	ID            string          `json:"id"`
	Type          string          `json:"type"`
	Source        string          `json:"source"`
	OccurredAt    time.Time       `json:"occurred_at"`
	CorrelationID string          `json:"correlation_id,omitempty"`
	Data          json.RawMessage `json:"data"`
}

type correlationKey struct{}

// WithCorrelationID stores a correlation id that New copies into every event built from ctx.
func WithCorrelationID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, correlationKey{}, id)
}

// CorrelationID returns the correlation id stored in ctx, or "".
func CorrelationID(ctx context.Context) string {
	id, _ := ctx.Value(correlationKey{}).(string)
	return id
}

// New builds an envelope for data. The correlation id is taken from ctx.
func New(ctx context.Context, eventType, source string, data any) (Envelope, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return Envelope{}, fmt.Errorf("marshal event data: %w", err)
	}
	return Envelope{
		ID:            uuid.NewString(),
		Type:          eventType,
		Source:        source,
		OccurredAt:    time.Now().UTC(),
		CorrelationID: CorrelationID(ctx),
		Data:          raw,
	}, nil
}

// Validate reports whether the envelope carries everything consumers rely on.
func (e Envelope) Validate() error {
	switch {
	case e.ID == "":
		return errors.New("event id is required")
	case e.Type == "":
		return errors.New("event type is required")
	case e.Source == "":
		return errors.New("event source is required")
	case len(e.Data) == 0:
		return errors.New("event data is required")
	}
	return nil
}

// Encode serializes the envelope for the wire.
func (e Envelope) Encode() ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

// Decode parses and validates a wire message.
func Decode(body []byte) (Envelope, error) {
	var e Envelope
	if err := json.Unmarshal(body, &e); err != nil {
		return Envelope{}, fmt.Errorf("decode event: %w", err)
	}
	if err := e.Validate(); err != nil {
		return Envelope{}, fmt.Errorf("invalid event: %w", err)
	}
	return e, nil
}

// DataAs unmarshals the event payload into v.
func (e Envelope) DataAs(v any) error {
	if err := json.Unmarshal(e.Data, v); err != nil {
		return fmt.Errorf("decode %s data: %w", e.Type, err)
	}
	return nil
}
