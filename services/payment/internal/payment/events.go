package payment

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/db"
)

// Event types on payment.events. Booking reads booking_id from the payload
// (services/booking/internal/eventsin).
const (
	EventPaymentSucceeded = "PaymentSucceeded"
	EventPaymentFailed    = "PaymentFailed"
	EventPaymentRefunded  = "PaymentRefunded"
)

// envelope is the shape of every message on Kafka (the same in every service).
type envelope struct {
	EventID     uuid.UUID `json:"event_id"`
	EventType   string    `json:"event_type"`
	AggregateID uuid.UUID `json:"aggregate_id"`
	OccurredAt  time.Time `json:"occurred_at"`
	Payload     any       `json:"payload"`
}

// eventPayload is the payload of every payment event.
type eventPayload struct {
	BookingID   uuid.UUID  `json:"booking_id"`
	PaymentID   uuid.UUID  `json:"payment_id"`
	AmountCents int64      `json:"amount_cents"`
	Currency    string     `json:"currency"`
	Status      string     `json:"status"`              // the payment's status after the event
	RefundID    *uuid.UUID `json:"refund_id,omitempty"` // PaymentRefunded only
}

// insertOutbox writes the event in the transaction that made the change it describes.
// The aggregate (and Kafka key) is the payment; there is one per booking, so a booking's
// payment events stay in order.
func insertOutbox(ctx context.Context, q *db.Queries, eventType string, p db.Payment, status string, refundID *uuid.UUID) error {
	body, err := json.Marshal(envelope{
		EventID:     uuid.New(),
		EventType:   eventType,
		AggregateID: p.ID,
		OccurredAt:  time.Now().UTC(),
		Payload: eventPayload{
			BookingID: p.BookingID, PaymentID: p.ID, AmountCents: p.AmountCents,
			Currency: p.Currency, Status: status, RefundID: refundID,
		},
	})
	if err != nil {
		return fmt.Errorf("marshal %s: %w", eventType, err)
	}
	if err := q.InsertOutboxEvent(ctx, db.InsertOutboxEventParams{
		AggregateID: p.ID, EventType: eventType, Payload: body,
	}); err != nil {
		return fmt.Errorf("insert outbox event: %w", err)
	}
	return nil
}

// recordSucceeded moves the payment to SUCCEEDED and writes PaymentSucceeded, once: if it
// was already moved (the webhook and CancelPayment can both learn it), nothing happens.
func recordSucceeded(ctx context.Context, q *db.Queries, p db.Payment) (bool, error) {
	n, err := q.MarkPaymentSucceeded(ctx, p.ID)
	if err != nil || n == 0 {
		return false, err
	}
	return true, insertOutbox(ctx, q, EventPaymentSucceeded, p, StatusSucceeded, nil)
}

// recordRefundSucceeded marks the refund and the payment refunded and writes
// PaymentRefunded, once.
func recordRefundSucceeded(ctx context.Context, q *db.Queries, p db.Payment, r db.Refund) (bool, error) {
	n, err := q.MarkRefundSucceeded(ctx, r.ID)
	if err != nil || n == 0 {
		return false, err
	}
	if _, err := q.MarkPaymentRefunded(ctx, p.ID); err != nil {
		return false, err
	}
	return true, insertOutbox(ctx, q, EventPaymentRefunded, p, StatusRefunded, &r.ID)
}
