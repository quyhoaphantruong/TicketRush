// Package availability implements GET /events/{id}/availability: the price of each seat
// and whether it can be held right now.
//
// It is for display only and may be out of date a moment later; POST /holds makes the real
// decision. In Phase 6 this moves to a Redis bitmap, because JSON for 50k seats is too large.
package availability

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/db"
)

// ErrEventNotFound: the event has no tickets (unknown event, or not published yet).
var ErrEventNotFound = errors.New("event not found")

// Seat is one seat's price and whether it is free. HELD and BOOKED seats are not available;
// a HELD seat whose grace period is over is.
type Seat struct {
	SeatID     uuid.UUID
	PriceCents int64
	Available  bool
}

// Event is the availability of every seat of one event, sorted by seat ID.
type Event struct {
	Currency string
	Seats    []Seat
}

// Service reads availability. It is safe for concurrent use.
type Service struct {
	q *db.Queries
}

func NewService(dbtx db.DBTX) *Service {
	return &Service{q: db.New(dbtx)}
}

// Get returns the availability of every seat of an event.
func (s *Service) Get(ctx context.Context, eventID uuid.UUID) (Event, error) {
	rows, err := s.q.GetAvailability(ctx, eventID)
	if err != nil {
		return Event{}, fmt.Errorf("get availability: %w", err)
	}
	if len(rows) == 0 {
		return Event{}, ErrEventNotFound
	}

	ev := Event{Currency: rows[0].Currency, Seats: make([]Seat, len(rows))}
	for i, r := range rows {
		if r.Currency != ev.Currency {
			return Event{}, fmt.Errorf("event %s has mixed currencies: %s and %s", eventID, ev.Currency, r.Currency)
		}
		ev.Seats[i] = Seat{SeatID: r.SeatID, PriceCents: r.PriceCents, Available: r.Available}
	}
	return ev, nil
}
