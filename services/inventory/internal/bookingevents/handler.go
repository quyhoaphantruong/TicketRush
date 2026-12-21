// Package bookingevents is inventory's consumer of booking.events (docs/adr/kafka.md).
//
// Inventory only cares about one event: a paid booking was cancelled, so its BOOKED seats go
// back on sale. Unpaid cancellations don't need it: booking frees those seats at once with the
// ReleaseHold call. Every other event type is skipped.
package bookingevents

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/pkg/consume"
)

const eventBookingCancelled = "BookingCancelled"

// Releaser frees a booking's seats, once per message. *hold.Service implements it.
type Releaser interface {
	ReleaseBooked(ctx context.Context, messageID, bookingID uuid.UUID) (int64, error)
}

type cancelledPayload struct {
	BookingID uuid.UUID `json:"booking_id"`
	Paid      bool      `json:"paid"`
}

// Handler returns the consume.Handler for booking.events.
func Handler(r Releaser, log *slog.Logger) consume.Handler {
	return func(ctx context.Context, m consume.Message) error {
		if m.EventType != eventBookingCancelled {
			return nil
		}
		var p cancelledPayload
		if err := json.Unmarshal(m.Payload, &p); err != nil {
			return fmt.Errorf("decode %s payload: %w", m.EventType, err)
		}
		if !p.Paid {
			return nil
		}
		if p.BookingID == uuid.Nil {
			return fmt.Errorf("%s %s has no booking_id", m.EventType, m.EventID)
		}
		n, err := r.ReleaseBooked(ctx, m.EventID, p.BookingID)
		if err != nil {
			return err
		}
		log.InfoContext(ctx, "freed seats of a cancelled paid booking", "booking_id", p.BookingID, "seats", n)
		return nil
	}
}
