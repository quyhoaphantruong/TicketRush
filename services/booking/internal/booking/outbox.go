package booking

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/db"
)

// Event types on booking.events.
const (
	eventTypeBookingConfirmed = "BookingConfirmed"
	eventTypeBookingCancelled = "BookingCancelled"
	eventTypeBookingExpired   = "BookingExpired"
	eventTypeBookingRefunded  = "BookingRefunded"
)

// Why a booking was cancelled, in BookingCancelled.
const (
	reasonUser         = "USER_CANCELLED"
	reasonSeatsLost    = "SEATS_LOST"
	reasonHoldReleased = "HOLD_RELEASED"
)

// envelope is the shape of every message this service puts on Kafka (same as inventory's).
type envelope struct {
	EventID     uuid.UUID `json:"event_id"`
	EventType   string    `json:"event_type"`
	AggregateID uuid.UUID `json:"aggregate_id"`
	OccurredAt  time.Time `json:"occurred_at"`
	Payload     any       `json:"payload"`
}

// bookingPayload is the payload of every booking event. Inventory reads booking_id from
// BookingCancelled (paid: true) to free the booked seats; notification reads the rest.
type bookingPayload struct {
	BookingID  uuid.UUID   `json:"booking_id"`
	UserID     uuid.UUID   `json:"user_id"`
	EventID    uuid.UUID   `json:"event_id"`
	HoldID     uuid.UUID   `json:"hold_id"`
	SeatIDs    []uuid.UUID `json:"seat_ids"`
	TotalCents int64       `json:"total_cents"`
	Currency   string      `json:"currency"`
	Status     string      `json:"status"`
	Reason     string      `json:"reason,omitempty"` // BookingCancelled only
	Paid       bool        `json:"paid"`             // true: the money was taken, a refund follows
}

// insertOutbox writes the event in the transaction that made the change it describes.
func insertOutbox(ctx context.Context, q *db.Queries, eventType string, b db.Booking, to, reason string, paid bool) error {
	items, err := q.ListBookingItems(ctx, []uuid.UUID{b.ID})
	if err != nil {
		return fmt.Errorf("list items: %w", err)
	}
	seats := make([]uuid.UUID, len(items))
	for i, it := range items {
		seats[i] = it.SeatID
	}
	body, err := json.Marshal(envelope{
		EventID:     uuid.New(),
		EventType:   eventType,
		AggregateID: b.ID,
		OccurredAt:  time.Now().UTC(),
		Payload: bookingPayload{
			BookingID: b.ID, UserID: b.UserID, EventID: b.EventID, HoldID: b.HoldID, SeatIDs: seats,
			TotalCents: b.TotalCents, Currency: b.Currency, Status: to, Reason: reason, Paid: paid,
		},
	})
	if err != nil {
		return fmt.Errorf("marshal %s: %w", eventType, err)
	}
	if err := q.InsertOutboxEvent(ctx, db.InsertOutboxEventParams{
		AggregateID: b.ID, EventType: eventType, Payload: body,
	}); err != nil {
		return fmt.Errorf("insert outbox event: %w", err)
	}
	return nil
}
