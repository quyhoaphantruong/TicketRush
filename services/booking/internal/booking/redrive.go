package booking

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/db"
)

// RedriveBatch finishes work that was left half done, up to limit bookings of each kind,
// and returns how many it finished (ADR: crash recovery):
//
//   - PENDING_PAYMENT past expires_at: the 10-minute timer step (expire).
//   - CANCELLED and paid, refund never started: RefundPayment again.
//
// Each booking gets its own transaction that claims it with FOR UPDATE SKIP LOCKED and
// keeps the lock while calling payment and inventory. So with several pods every booking
// is worked on by one of them at a time, and an API call on the same booking waits for
// the lock, then sees the new status and does nothing. A booking that fails is skipped
// for the rest of this pass and tried again on the next tick.
func (s *Service) RedriveBatch(ctx context.Context, limit int) (int, error) {
	expired, err1 := s.redrive(ctx, limit, (*db.Queries).ClaimExpiredBooking, s.expire)
	refunds, err2 := s.redrive(ctx, limit, (*db.Queries).ClaimRefundDue, s.refundStep)
	return expired + refunds, errors.Join(err1, err2)
}

type claimFunc func(q *db.Queries, ctx context.Context, skip []uuid.UUID) (db.Booking, error)
type stepFunc func(ctx context.Context, r *runner, b db.Booking) (db.Booking, error)

// refundStep is refund, failing when the refund didn't start, so the batch counts it right.
func (s *Service) refundStep(ctx context.Context, r *runner, b db.Booking) (db.Booking, error) {
	b, err := s.refund(ctx, r, b)
	if err == nil && b.RefundRequestedAt == nil {
		err = unavailable("payment RefundPayment", errors.New("refund not started"))
	}
	return b, err
}

func (s *Service) redrive(ctx context.Context, limit int, claim claimFunc, step stepFunc) (int, error) {
	var skip []uuid.UUID
	var errs []error
	done := 0
	for done+len(skip) < limit && ctx.Err() == nil {
		b, ok, err := s.redriveOne(ctx, claim, step, skip)
		if err != nil {
			s.log.WarnContext(ctx, "re-drive failed, retrying next tick", "booking_id", b.ID, "status", b.Status, "err", err)
			errs = append(errs, err)
			if b.ID == uuid.Nil {
				break // the claim itself failed: stop this pass
			}
			skip = append(skip, b.ID)
			continue
		}
		if !ok {
			break // nothing left (or other pods have the rest locked)
		}
		done++
	}
	return done, errors.Join(errs...)
}

// redriveOne claims one booking and runs step on it, all in one transaction.
func (s *Service) redriveOne(ctx context.Context, claim claimFunc, step stepFunc, skip []uuid.UUID) (db.Booking, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return db.Booking{}, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit

	q := s.q.WithTx(tx)
	if skip == nil {
		skip = []uuid.UUID{} // NULL would make NOT (id = ANY(NULL)) never true
	}
	b, err := claim(q, ctx, skip)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Booking{}, false, nil
	}
	if err != nil {
		return db.Booking{}, false, err
	}
	// Steps record in savepoints of this transaction, so they never wait on our own lock.
	r := &runner{q: q, begin: tx.Begin}
	if _, err := step(ctx, r, b); err != nil {
		return b, false, err
	}
	return b, true, tx.Commit(ctx)
}
