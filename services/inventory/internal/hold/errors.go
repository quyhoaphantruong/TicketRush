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
	// ErrHoldNotFound: no such hold, or it belongs to another user (the API answers 404 for both).
	ErrHoldNotFound = errors.New("hold not found")
	// ErrHoldAlreadyUsed: the hold was confirmed into a booking, so it can't be released.
	ErrHoldAlreadyUsed = errors.New("hold already used by a booking")
	// ErrSeatsLost: ConfirmHold could not book every seat (someone else took one after the
	// hold expired). Nothing was booked; the booking must be refunded.
	ErrSeatsLost = errors.New("seats lost")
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
