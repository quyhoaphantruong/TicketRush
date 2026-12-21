package hold

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/db"
)

// Hold statuses, as stored in seat_holds.status.
const (
	StatusActive    = "ACTIVE"
	StatusConfirmed = "CONFIRMED"
	StatusReleased  = "RELEASED"
	StatusExpired   = "EXPIRED"
)

// SeatPrice is one seat of a hold and what it costs. The booking service copies these
// into its booking items.
type SeatPrice struct {
	SeatID     uuid.UUID
	PriceCents int64
}

// Details is a hold as the booking service sees it (internal GetHold call).
type Details struct {
	Hold
	UserID uuid.UUID
	Status string
	Seats  []SeatPrice // sorted by seat ID, same order as Hold.SeatIDs
}

// Get returns a hold for the booking service. The caller checks the owner and the expiry.
func (s *Service) Get(ctx context.Context, holdID uuid.UUID) (Details, error) {
	sh, err := s.q.GetHold(ctx, holdID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Details{}, ErrHoldNotFound
	}
	if err != nil {
		return Details{}, fmt.Errorf("get hold: %w", err)
	}
	h, seats, err := s.price(ctx, sh)
	if err != nil {
		return Details{}, err
	}
	return Details{Hold: h, UserID: sh.UserID, Status: sh.Status, Seats: seats}, nil
}

// Release gives a hold up early (DELETE /holds/{id}): the seats are free again at once.
// Releasing a hold that is already RELEASED or EXPIRED succeeds and changes nothing.
func (s *Service) Release(ctx context.Context, userID, holdID uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)

		// Lock the hold first, then its tickets: the same order as POST /holds and Confirm.
		sh, err := q.GetHoldForUpdate(ctx, holdID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrHoldNotFound
		}
		if err != nil {
			return fmt.Errorf("get hold: %w", err)
		}
		if sh.UserID != userID {
			// Same answer as "no such hold", so we don't reveal that it exists.
			return ErrHoldNotFound
		}

		switch sh.Status {
		case StatusConfirmed:
			return ErrHoldAlreadyUsed
		case StatusReleased, StatusExpired:
			return nil
		}

		if _, err := q.FinishHold(ctx, db.FinishHoldParams{Status: StatusReleased, ID: sh.ID}); err != nil {
			return fmt.Errorf("finish hold: %w", err)
		}
		if _, err := q.ReleaseHoldTickets(ctx, uuid.NullUUID{UUID: sh.ID, Valid: true}); err != nil {
			return fmt.Errorf("release tickets: %w", err)
		}
		return insertHoldReleased(ctx, q, sh)
	})
}

// Confirm books every seat of a hold for a booking, after its payment succeeded
// (internal ConfirmHold call). It also handles a late payment: if the hold has expired
// but its seats are still free (or still held by it), they are booked anyway.
//
// It returns ErrSeatsLost, and books nothing, if any seat now belongs to someone else.
// Calling it again with the same booking succeeds and changes nothing.
func (s *Service) Confirm(ctx context.Context, holdID, bookingID uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)

		sh, err := q.GetHoldForUpdate(ctx, holdID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrHoldNotFound
		}
		if err != nil {
			return fmt.Errorf("get hold: %w", err)
		}

		n, err := q.ConfirmTickets(ctx, db.ConfirmTicketsParams{
			HoldID:    uuid.NullUUID{UUID: sh.ID, Valid: true},
			BookingID: uuid.NullUUID{UUID: bookingID, Valid: true},
			EventID:   sh.EventID,
			SeatIds:   sh.SeatIds,
		})
		if err != nil {
			return fmt.Errorf("confirm tickets: %w", err)
		}
		if int(n) != len(sh.SeatIds) {
			// Rolls back the seats that were booked, so it's all or nothing.
			return ErrSeatsLost
		}

		changed, err := q.MarkHoldConfirmed(ctx, sh.ID)
		if err != nil {
			return fmt.Errorf("mark hold confirmed: %w", err)
		}
		if changed == 0 {
			return nil // a retry: already confirmed, and SeatsBooked was sent the first time
		}
		return insertSeatsBooked(ctx, q, sh, bookingID)
	})
}

// ReleaseBooked frees the seats of a paid booking that was cancelled (BookingCancelled with
// paid: true, from booking.events). messageID is the Kafka event_id: it is recorded in the
// same transaction, so a redelivered message changes nothing. It returns how many seats were
// freed (0 for a duplicate, or if they were already free).
func (s *Service) ReleaseBooked(ctx context.Context, messageID, bookingID uuid.UUID) (int64, error) {
	var freed int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		fresh, err := q.TryMarkProcessed(ctx, messageID)
		if err != nil {
			return fmt.Errorf("mark processed: %w", err)
		}
		if fresh == 0 {
			return nil // already handled
		}
		freed, err = q.ReleaseBookedTickets(ctx, uuid.NullUUID{UUID: bookingID, Valid: true})
		if err != nil {
			return fmt.Errorf("release booked tickets: %w", err)
		}
		return nil
	})
	return freed, err
}
