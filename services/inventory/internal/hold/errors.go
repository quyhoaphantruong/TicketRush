package hold

import (
	"errors"
	"fmt"

	"github.com/google/uuid"
)

var (
	// ErrInvalidSeats: no seats, more than MaxSeatsPerHold, duplicates, or seats not in the event.
	ErrInvalidSeats = errors.New("invalid seats")
	// ErrActiveHoldExists: the user already has an ACTIVE hold for this event.
	ErrActiveHoldExists = errors.New("user already has an active hold for this event")
	// ErrIdempotencyKeyReused: same user and key, but a different event or seat set.
	ErrIdempotencyKeyReused = errors.New("idempotency key reused with a different request")
)

// SeatTakenError lists the requested seats that someone else holds or has booked.
type SeatTakenError struct {
	SeatIDs []uuid.UUID
}

// Create returns a SeatTakenError value, so `var e hold.SeatTakenError; errors.As(err, &e)` works.
func (e SeatTakenError) Error() string {
	return fmt.Sprintf("%d seat(s) already taken", len(e.SeatIDs))
}

// As also lets callers write `var e *hold.SeatTakenError; errors.As(err, &e)`.
func (e SeatTakenError) As(target any) bool {
	if p, ok := target.(**SeatTakenError); ok {
		*p = &e
		return true
	}
	return false
}
