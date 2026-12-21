package booking

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/db"
)

// errDuplicate: the event being handled is already in processed_messages.
var errDuplicate = errors.New("event already processed")

// runner is how a saga step reads and records.
//
// Steps started by the API or by an event read through the pool and open a transaction
// per record. The re-driver already holds the booking's row lock in its own transaction,
// so its steps must read and record inside that one: a second transaction would wait on
// the re-driver's own lock forever.
type runner struct {
	q     *db.Queries
	begin func(ctx context.Context) (pgx.Tx, error) // pool.Begin, or outer.Begin (a savepoint)

	// eventID, when set, is saved in processed_messages in the first record transaction,
	// so "handled the event" and "moved the booking" commit together.
	eventID uuid.UUID
	marked  bool
}

func (s *Service) poolRunner() *runner {
	return &runner{q: s.q, begin: s.pool.Begin}
}

// record runs fn in one transaction.
func (r *runner) record(ctx context.Context, fn func(q *db.Queries) error) error {
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit
	q := r.q.WithTx(tx)
	if r.eventID != uuid.Nil && !r.marked {
		n, err := q.TryMarkProcessed(ctx, r.eventID)
		if err != nil {
			return err
		}
		if n == 0 {
			return errDuplicate // a concurrent delivery got there first
		}
	}
	if err := fn(q); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	r.marked = r.eventID != uuid.Nil
	return nil
}

// transition moves b from b.Status to `to` with a compare-and-set and writes the event,
// in one transaction. moved is false if someone else already moved the booking: then
// nothing is written and the caller just re-reads it.
func (s *Service) transition(ctx context.Context, r *runner, b db.Booking, to string, setPaid bool, eventType, reason string) (moved bool, err error) {
	err = r.record(ctx, func(q *db.Queries) error {
		arg := db.SetStatusParams{ToStatus: to, ID: b.ID, FromStatus: b.Status}
		var n int64
		var err error
		if setPaid {
			n, err = q.SetStatusPaid(ctx, db.SetStatusPaidParams(arg))
		} else {
			n, err = q.SetStatus(ctx, arg)
		}
		if err != nil || n == 0 {
			return err
		}
		moved = true
		paid := setPaid || b.PaidAt != nil
		return insertOutbox(ctx, q, eventType, b, to, reason, paid)
	})
	if err != nil {
		return false, fmt.Errorf("%s -> %s: %w", b.Status, to, err)
	}
	if moved {
		s.log.InfoContext(ctx, "booking moved", "booking_id", b.ID, "from", b.Status, "to", to, "reason", reason)
	}
	return moved, nil
}

func (r *runner) load(ctx context.Context, id uuid.UUID) (db.Booking, error) {
	b, err := r.q.GetBooking(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrBookingNotFound
	}
	return b, err
}

// ---------- steps ----------

// onPaid runs when booking learns the payment succeeded: the PaymentSucceeded event,
// CancelPayment answering ALREADY_PAID, or the dev endpoint.
//
//	ConfirmHold = CONFIRMED  -> CONFIRMED (BookingConfirmed)
//	ConfirmHold = SEATS_LOST -> CANCELLED (BookingCancelled, paid), then RefundPayment
//
// ConfirmHold also books a late payment's seats if they are still free, so the booking
// being past expires_at doesn't matter here.
func (s *Service) onPaid(ctx context.Context, r *runner, b db.Booking) (db.Booking, error) {
	if b.Status != StatusPendingPayment {
		// Already handled (a retry or duplicate). EXPIRED can't be paid: it only happens
		// after CancelPayment answered CANCELLED.
		if b.Status == StatusExpired {
			s.log.WarnContext(ctx, "payment succeeded for an expired booking", "booking_id", b.ID)
		}
		return b, nil
	}
	res, err := s.inv.ConfirmHold(ctx, b.HoldID, b.ID)
	if err != nil {
		return b, unavailable("inventory ConfirmHold", err)
	}
	if res == Confirmed {
		if _, err := s.transition(ctx, r, b, StatusConfirmed, true, eventTypeBookingConfirmed, ""); err != nil {
			return b, err
		}
		return r.load(ctx, b.ID)
	}

	moved, err := s.transition(ctx, r, b, StatusCancelled, true, eventTypeBookingCancelled, reasonSeatsLost)
	if err != nil {
		return b, err
	}
	if b, err = r.load(ctx, b.ID); err != nil || !moved {
		return b, err
	}
	return s.refund(ctx, r, b)
}

// refund starts the refund of a paid, cancelled booking, then records that it started.
// A failed call is logged, not returned: the cancellation is already recorded, and the
// re-driver retries the refund (CANCELLED, paid, refund_requested_at empty).
func (s *Service) refund(ctx context.Context, r *runner, b db.Booking) (db.Booking, error) {
	if b.Status != StatusCancelled || b.PaidAt == nil || b.RefundRequestedAt != nil {
		return b, nil
	}
	if err := s.pay.RefundPayment(ctx, b.ID); err != nil {
		s.log.WarnContext(ctx, "refund failed, the re-driver will retry", "booking_id", b.ID, "err", err)
		return b, nil
	}
	if err := r.record(ctx, func(q *db.Queries) error {
		_, err := q.MarkRefundRequested(ctx, b.ID)
		return err
	}); err != nil {
		return b, err
	}
	return r.load(ctx, b.ID)
}

// expire is the 10-minute timer step for a PENDING_PAYMENT booking past expires_at:
//
//	CancelPayment = CANCELLED    -> ReleaseHold -> EXPIRED (BookingExpired)
//	CancelPayment = ALREADY_PAID -> carry on as paid (onPaid)
func (s *Service) expire(ctx context.Context, r *runner, b db.Booking) (db.Booking, error) {
	if b.Status != StatusPendingPayment {
		return b, nil
	}
	res, err := s.pay.CancelPayment(ctx, b.ID)
	if err != nil {
		return b, unavailable("payment CancelPayment", err)
	}
	if res == PaymentAlreadyPaid {
		return s.onPaid(ctx, r, b)
	}
	if err := s.releaseHold(ctx, b); err != nil {
		return b, err
	}
	if _, err := s.transition(ctx, r, b, StatusExpired, false, eventTypeBookingExpired, ""); err != nil {
		return b, err
	}
	return r.load(ctx, b.ID)
}

// holdGone handles HoldReleased / HoldExpired for a PENDING_PAYMENT booking: the seats
// are already free, so it only has to stop the payment (ADR: closing the "hold used" gap).
func (s *Service) holdGone(ctx context.Context, r *runner, b db.Booking) (db.Booking, error) {
	if b.Status != StatusPendingPayment {
		return b, nil
	}
	res, err := s.pay.CancelPayment(ctx, b.ID)
	if err != nil {
		return b, unavailable("payment CancelPayment", err)
	}
	if res == PaymentAlreadyPaid {
		return s.onPaid(ctx, r, b) // ConfirmHold decides: CONFIRMED, or SEATS_LOST -> refund
	}
	if _, err := s.transition(ctx, r, b, StatusCancelled, false, eventTypeBookingCancelled, reasonHoldReleased); err != nil {
		return b, err
	}
	return r.load(ctx, b.ID)
}

// releaseHold frees the seats of an unpaid booking at once. NOT_FOUND means there is
// nothing to free. If it fails the step fails, and the caller or re-driver runs it again;
// inventory's sweeper frees the seats at 12 minutes anyway.
func (s *Service) releaseHold(ctx context.Context, b db.Booking) error {
	err := s.inv.ReleaseHold(ctx, b.HoldID, b.UserID)
	if err == nil || errors.Is(err, ErrHoldNotFound) {
		return nil
	}
	if errors.Is(err, ErrHoldConfirmed) {
		// Inventory booked the seats but payment says unpaid: the two disagree. Don't
		// guess; leave the booking as it is and shout.
		return fmt.Errorf("hold %s is confirmed but payment was cancelled: %w", b.HoldID, err)
	}
	return unavailable("inventory ReleaseHold", err)
}

// cancel is POST /bookings/{id}/cancel on a booking the caller owns.
//
//	PENDING_PAYMENT: CancelPayment = CANCELLED -> ReleaseHold -> CANCELLED
//	                 CancelPayment = ALREADY_PAID -> onPaid, then as CONFIRMED
//	CONFIRMED:       CANCELLED (BookingCancelled, paid: inventory frees the booked
//	                 seats when it reads it), then RefundPayment. REFUNDED comes later.
//	CANCELLED, REFUNDED: nothing, same answer as the first time.
//	EXPIRED:         ErrNotCancellable.
//
// moved=false from a compare-and-set means someone else moved the booking meanwhile
// (payment arrived, the timer ran): re-read it and decide again.
func (s *Service) cancel(ctx context.Context, r *runner, b db.Booking) (db.Booking, error) {
	const maxRounds = 4 // each round moves the booking forward, so a few is plenty
	for range maxRounds {
		switch b.Status {
		case StatusCancelled, StatusRefunded:
			return b, nil
		case StatusExpired:
			return b, ErrNotCancellable
		case StatusConfirmed:
			moved, err := s.transition(ctx, r, b, StatusCancelled, false, eventTypeBookingCancelled, reasonUser)
			if err != nil {
				return b, err
			}
			if b, err = r.load(ctx, b.ID); err != nil {
				return b, err
			}
			if moved {
				return s.refund(ctx, r, b)
			}
		case StatusPendingPayment:
			res, err := s.pay.CancelPayment(ctx, b.ID)
			if err != nil {
				return b, unavailable("payment CancelPayment", err)
			}
			if res == PaymentAlreadyPaid {
				// Treat as paid: confirm (or SEATS_LOST -> refund), then the loop cancels it.
				if b, err = s.onPaid(ctx, r, b); err != nil {
					return b, err
				}
				continue
			}
			if err := s.releaseHold(ctx, b); err != nil {
				return b, err
			}
			if _, err := s.transition(ctx, r, b, StatusCancelled, false, eventTypeBookingCancelled, reasonUser); err != nil {
				return b, err
			}
			if b, err = r.load(ctx, b.ID); err != nil {
				return b, err
			}
		default:
			return b, fmt.Errorf("booking %s has unknown status %q", b.ID, b.Status)
		}
	}
	return b, fmt.Errorf("booking %s kept changing while cancelling", b.ID)
}

// ---------- entry points ----------

// Cancel cancels one of the user's bookings. Cancelling twice gives the same answer.
//
// TODO(EVENT_STARTED): the API refuses to cancel once the event has started (409
// EVENT_STARTED), but booking doesn't know the event's start time yet. Copy starts_at
// from catalog (or from GetHold) into the booking when it is created, then check it here.
func (s *Service) Cancel(ctx context.Context, userID, id uuid.UUID) (Booking, error) {
	r := s.poolRunner()
	row, err := r.load(ctx, id)
	if err == nil && row.UserID != userID {
		err = ErrBookingNotFound
	}
	if err != nil {
		return Booking{}, err
	}
	row, err = s.cancel(ctx, r, row)
	if err != nil {
		return Booking{}, err
	}
	return s.withItems(ctx, row)
}

// PaymentSucceeded confirms a booking after its payment succeeded. Safe to call twice.
// In Phase 2 the payment.events consumer calls it (through HandleEvent); in Phase 1 the
// dev endpoint POST /dev/bookings/{id}/pay does.
func (s *Service) PaymentSucceeded(ctx context.Context, bookingID uuid.UUID) (Booking, error) {
	r := s.poolRunner()
	row, err := r.load(ctx, bookingID)
	if err != nil {
		return Booking{}, err
	}
	if row, err = s.onPaid(ctx, r, row); err != nil {
		return Booking{}, err
	}
	return s.withItems(ctx, row)
}

// PaymentFailed does nothing to the booking, on purpose (ADR): the user may try another
// card until the 10-minute timer ends, and the timer cleans up if they don't.
func (s *Service) PaymentFailed(ctx context.Context, bookingID uuid.UUID) error {
	s.log.InfoContext(ctx, "payment failed; booking stays PENDING_PAYMENT until it expires", "booking_id", bookingID)
	return nil
}
