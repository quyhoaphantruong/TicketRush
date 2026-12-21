// Package eventsin is booking's Kafka consumer side: it turns messages from payment.events
// and inventory.events into booking.Event and hands them to booking.Service.HandleEvent,
// which applies each one exactly once (processed_messages). See docs/adr/saga.md.
package eventsin

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/pkg/consume"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
)

// EventHandler is what the consumer needs. *booking.Service implements it.
type EventHandler interface {
	HandleEvent(ctx context.Context, ev booking.Event) error
}

// The payload fields booking reads. Payment events name the booking; inventory events name
// the hold (inventory doesn't know about bookings).
type payload struct {
	BookingID uuid.UUID `json:"booking_id"`
	HoldID    uuid.UUID `json:"hold_id"`
}

// Handler returns the consume.Handler for payment.events and inventory.events.
// Event types booking doesn't use (SeatsHeld, SeatsBooked, ...) are skipped.
func Handler(h EventHandler) consume.Handler {
	return func(ctx context.Context, m consume.Message) error {
		var needBooking bool
		switch m.EventType {
		case booking.EventPaymentSucceeded, booking.EventPaymentFailed, booking.EventPaymentRefunded:
			needBooking = true
		case booking.EventHoldReleased, booking.EventHoldExpired:
		default:
			return nil
		}

		var p payload
		if err := json.Unmarshal(m.Payload, &p); err != nil {
			return fmt.Errorf("decode %s payload: %w", m.EventType, err)
		}
		if needBooking && p.BookingID == uuid.Nil {
			return fmt.Errorf("%s %s has no booking_id", m.EventType, m.EventID)
		}
		if !needBooking && p.HoldID == uuid.Nil {
			return fmt.Errorf("%s %s has no hold_id", m.EventType, m.EventID)
		}
		return h.HandleEvent(ctx, booking.Event{ID: m.EventID, Type: m.EventType, BookingID: p.BookingID, HoldID: p.HoldID})
	}
}
