package booking

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/db"
)

// Event types booking reacts to.
const (
	EventPaymentSucceeded = "PaymentSucceeded" // payment.events
	EventPaymentFailed    = "PaymentFailed"    // payment.events
	EventPaymentRefunded  = "PaymentRefunded"  // payment.events
	EventHoldReleased     = "HoldReleased"     // inventory.events
	EventHoldExpired      = "HoldExpired"      // inventory.events
)

// Event is the part of a Kafka message booking needs. The Phase 2 consumers decode the
// envelope (event_id, event_type, payload.booking_id or payload.hold_id) into it.
type Event struct {
	ID        uuid.UUID // event_id: the dedupe key
	Type      string
	BookingID uuid.UUID // payment events
	HoldID    uuid.UUID // inventory events
}

// HandleEvent applies one event at least once and its effect exactly once: the event_id
// goes into processed_messages in the same transaction as the booking change, and a
// redelivered event is skipped. An error means "not handled": don't commit the Kafka
// offset, the message comes again. The Kafka consumer (internal/eventsin) calls it.
func (s *Service) HandleEvent(ctx context.Context, ev Event) error {
	if ev.ID == uuid.Nil {
		return errors.New("event has no event_id")
	}
	if seen, err := s.q.IsProcessed(ctx, ev.ID); err != nil || seen {
		return err
	}
	r := s.poolRunner()
	r.eventID = ev.ID

	err := s.applyEvent(ctx, r, ev)
	if err == nil && !r.marked {
		// Nothing to change (e.g. the booking had already moved): still remember the event.
		err = r.record(ctx, func(*db.Queries) error { return nil })
	}
	if errors.Is(err, errDuplicate) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", ev.Type, ev.ID, err)
	}
	return nil
}

func (s *Service) applyEvent(ctx context.Context, r *runner, ev Event) error {
	switch ev.Type {
	case EventPaymentSucceeded:
		b, err := r.load(ctx, ev.BookingID)
		if err != nil {
			return ignoreUnknown(err)
		}
		_, err = s.onPaid(ctx, r, b)
		return err

	case EventPaymentFailed:
		return s.PaymentFailed(ctx, ev.BookingID)

	case EventPaymentRefunded:
		b, err := r.load(ctx, ev.BookingID)
		if err != nil {
			return ignoreUnknown(err)
		}
		if b.Status != StatusCancelled {
			return nil // only a cancelled booking is refunded; anything else is a duplicate
		}
		_, err = s.transition(ctx, r, b, StatusRefunded, false, eventTypeBookingRefunded, "")
		return err

	case EventHoldReleased, EventHoldExpired:
		b, err := r.q.GetBookingByHoldID(ctx, ev.HoldID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // a hold nobody booked: nothing to do
		}
		if err != nil {
			return err
		}
		_, err = s.holdGone(ctx, r, b)
		return err
	}
	s.log.InfoContext(ctx, "ignoring event type", "event_type", ev.Type, "event_id", ev.ID)
	return nil
}

// ignoreUnknown: an event about a booking this service doesn't have can never succeed,
// so it is remembered and skipped instead of blocking the partition.
func ignoreUnknown(err error) error {
	if errors.Is(err, ErrBookingNotFound) {
		return nil
	}
	return err
}
