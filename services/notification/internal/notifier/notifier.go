// Package notifier delivers notifications to customers.
package notifier

import (
	"context"
	"log/slog"
)

// Notification is a message for one customer.
type Notification struct {
	UserID  string
	OrderID string
	Kind    string // order.confirmed, order.rejected, order.cancelled
	Subject string
	Body    string
}

// Notifier sends a notification. Implementations must return an error when delivery
// failed, so the event is retried.
type Notifier interface {
	Send(ctx context.Context, n Notification) error
}

// Log "delivers" notifications by writing them to the log. It stands in for a real
// channel (Amazon SES for email, SNS for SMS and push) until one is wired in.
type Log struct{ log *slog.Logger }

func NewLog(log *slog.Logger) *Log { return &Log{log: log} }

func (l *Log) Send(_ context.Context, n Notification) error {
	l.log.Info("notification sent",
		"user_id", n.UserID,
		"order_id", n.OrderID,
		"kind", n.Kind,
		"subject", n.Subject,
		"body", n.Body,
	)
	return nil
}
