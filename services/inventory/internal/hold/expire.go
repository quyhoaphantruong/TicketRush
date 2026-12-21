package hold

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/db"
)

// ExpireBatch is one sweeper transaction: it expires up to limit ACTIVE holds whose
// 2-minute grace period is over, frees their seats and writes HoldExpired for each.
// It returns how many holds it expired. If it returns limit, there may be more.
//
// Several pods can call it at once: ClaimExpiredHolds uses SKIP LOCKED, so a hold
// another sweeper is working on is skipped, and each hold is expired exactly once.
func (s *Service) ExpireBatch(ctx context.Context, limit int) (int, error) {
	var expired int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)

		holds, err := q.ClaimExpiredHolds(ctx, int32(limit))
		if err != nil {
			return fmt.Errorf("claim expired holds: %w", err)
		}
		for _, sh := range holds {
			if err := expireClaimed(ctx, q, sh); err != nil {
				return err
			}
		}
		expired = len(holds)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return expired, nil
}

// expireClaimed expires one hold that this transaction has locked.
// Same order as Release: the hold row first, then its tickets.
func expireClaimed(ctx context.Context, q *db.Queries, sh db.SeatHold) error {
	n, err := q.FinishHold(ctx, db.FinishHoldParams{Status: StatusExpired, ID: sh.ID})
	if err != nil {
		return fmt.Errorf("expire hold %s: %w", sh.ID, err)
	}
	if n == 0 {
		// Can't happen while we hold the row lock, but never send HoldExpired for a hold
		// that wasn't ACTIVE.
		return nil
	}
	// Only frees seats still pointing at this hold, never ones someone else took over.
	if _, err := q.ReleaseHoldTickets(ctx, uuid.NullUUID{UUID: sh.ID, Valid: true}); err != nil {
		return fmt.Errorf("release tickets of hold %s: %w", sh.ID, err)
	}
	return insertHoldExpired(ctx, q, sh)
}
