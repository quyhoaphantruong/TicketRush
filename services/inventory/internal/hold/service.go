// Package hold implements POST /holds: putting up to 6 seats on hold for 10 minutes.
package hold

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/db"
)

// MaxSeatsPerHold is the most seats one hold may contain.
const MaxSeatsPerHold = 6

// Constraint names from db/migrations/000001_init.up.sql.
const (
	constraintOneActivePerUserEvent = "seat_holds_one_active_per_user_event"
	constraintUserIdempotencyKey    = "seat_holds_user_id_idempotency_key_key"
	pgUniqueViolation               = "23505"
)

// CreateInput is one POST /holds request. UserID comes from the gateway, never the body.
type CreateInput struct {
	UserID         uuid.UUID
	EventID        uuid.UUID
	SeatIDs        []uuid.UUID
	IdempotencyKey string
}

// Hold is the result of a successful (or replayed) POST /holds. SeatIDs are sorted.
type Hold struct {
	ID         uuid.UUID
	EventID    uuid.UUID
	SeatIDs    []uuid.UUID
	TotalCents int64
	Currency   string
	ExpiresAt  time.Time
}

// Service creates holds. It is safe for concurrent use.
type Service struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, q: db.New(pool)}
}

// errSeatsUnavailable is internal: it makes BeginFunc roll back when HoldTickets came up short.
var errSeatsUnavailable = errors.New("some seats unavailable")

// errKeyRace is internal: a concurrent request with the same idempotency key committed first.
var errKeyRace = errors.New("idempotency key race")

// Create holds all the requested seats or none of them.
func (s *Service) Create(ctx context.Context, in CreateInput) (Hold, error) {
	seats, err := normalizeSeats(in.SeatIDs)
	if err != nil {
		return Hold{}, err
	}

	// Fast path for a client retry: no transaction, no locks.
	if h, found, err := s.replay(ctx, in, seats); err != nil || found {
		return h, err
	}

	h, err := s.create(ctx, in, seats)
	switch {
	case errors.Is(err, errKeyRace), errors.Is(err, ErrActiveHoldExists):
		// Two requests with the same key raced, and the other one won. Postgres may report the
		// clash on either unique index, so check for a replay in both cases.
		if h, found, rerr := s.replay(ctx, in, seats); rerr != nil || found {
			return h, rerr
		}
		if errors.Is(err, errKeyRace) {
			return Hold{}, errors.New("hold: idempotency key clashed but no hold found")
		}
		return Hold{}, err
	case errors.Is(err, errSeatsUnavailable):
		// The transaction has rolled back, so this read sees only other people's holds.
		return Hold{}, s.unavailableSeatsError(ctx, in.EventID, seats)
	}
	return h, err
}

// normalizeSeats validates the seat list and returns a sorted copy.
// Sorting makes responses deterministic; lock ordering itself is done in SQL.
func normalizeSeats(ids []uuid.UUID) ([]uuid.UUID, error) {
	if len(ids) == 0 || len(ids) > MaxSeatsPerHold {
		return nil, ErrInvalidSeats
	}
	seats := slices.Clone(ids)
	sortUUIDs(seats)
	for i := 1; i < len(seats); i++ {
		if seats[i] == seats[i-1] {
			return nil, ErrInvalidSeats
		}
	}
	return seats, nil
}

// sortUUIDs sorts byte-wise, the same order Postgres uses for uuid.
func sortUUIDs(ids []uuid.UUID) {
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
}

// create runs the hold transaction: expire the user's stale hold, CreateHold, HoldTickets,
// outbox, COMMIT.
func (s *Service) create(ctx context.Context, in CreateInput, seats []uuid.UUID) (Hold, error) {
	var h Hold
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)

		if err := expireStaleUserHold(ctx, q, in.UserID, in.EventID); err != nil {
			return err
		}

		sh, err := q.CreateHold(ctx, db.CreateHoldParams{
			UserID:         in.UserID,
			EventID:        in.EventID,
			SeatIds:        seats,
			IdempotencyKey: in.IdempotencyKey,
		})
		if err != nil {
			return mapCreateHoldError(err)
		}

		// FOR UPDATE inside HoldTickets is what stops two buyers getting the same seat:
		// the loser waits for the winner's row lock, then the re-checked WHERE drops the seat.
		rows, err := q.HoldTickets(ctx, db.HoldTicketsParams{
			HoldID:    uuid.NullUUID{UUID: sh.ID, Valid: true},
			ExpiresAt: sh.ExpiresAt,
			EventID:   in.EventID,
			SeatIds:   seats,
		})
		if err != nil {
			return fmt.Errorf("hold tickets: %w", err)
		}
		if len(rows) != len(seats) {
			return errSeatsUnavailable
		}

		total, currency, err := sumPrices(rows)
		if err != nil {
			return err
		}
		if err := insertSeatsHeld(ctx, q, sh); err != nil {
			return err
		}

		h = toHold(sh, total, currency)
		return nil
	})
	return h, err
}

// expireStaleUserHold ends this user's ACTIVE hold for the event if its time is over but the
// sweeper hasn't got to it yet. Without this, CreateHold would fail with ACTIVE_HOLD_EXISTS.
// It runs in the caller's transaction: if the new hold then fails, the old one stays ACTIVE.
func expireStaleUserHold(ctx context.Context, q *db.Queries, userID, eventID uuid.UUID) error {
	old, err := q.ExpireStaleUserHold(ctx, db.ExpireStaleUserHoldParams{UserID: userID, EventID: eventID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("expire stale hold: %w", err)
	}
	// Only frees seats still pointing at the old hold, never ones someone else took over.
	if _, err := q.ReleaseHoldTickets(ctx, uuid.NullUUID{UUID: old.ID, Valid: true}); err != nil {
		return fmt.Errorf("release stale hold %s: %w", old.ID, err)
	}
	return insertHoldExpired(ctx, q, old)
}

// mapCreateHoldError turns unique violations from CreateHold into domain errors.
func mapCreateHoldError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
		switch pgErr.ConstraintName {
		case constraintOneActivePerUserEvent:
			return ErrActiveHoldExists
		case constraintUserIdempotencyKey:
			return errKeyRace
		}
	}
	return fmt.Errorf("create hold: %w", err)
}

// unavailableSeatsError decides between 409 SEAT_TAKEN and 400 INVALID_SEATS.
func (s *Service) unavailableSeatsError(ctx context.Context, eventID uuid.UUID, seats []uuid.UUID) error {
	taken, err := s.q.ListUnavailableSeats(ctx, db.ListUnavailableSeatsParams{
		EventID: eventID,
		SeatIds: seats,
	})
	if err != nil {
		return fmt.Errorf("list unavailable seats: %w", err)
	}
	if len(taken) == 0 {
		// Nothing is taken, so some seat does not exist in this event.
		return ErrInvalidSeats
	}
	sortUUIDs(taken)
	return SeatTakenError{SeatIDs: taken}
}

// replay returns the existing hold for (user, idempotency key), if there is one.
func (s *Service) replay(ctx context.Context, in CreateInput, seats []uuid.UUID) (Hold, bool, error) {
	sh, err := s.q.GetHoldByIdempotencyKey(ctx, db.GetHoldByIdempotencyKeyParams{
		UserID:         in.UserID,
		IdempotencyKey: in.IdempotencyKey,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Hold{}, false, nil
	}
	if err != nil {
		return Hold{}, false, fmt.Errorf("get hold by idempotency key: %w", err)
	}

	stored := slices.Clone(sh.SeatIds)
	sortUUIDs(stored)
	if sh.EventID != in.EventID || !slices.Equal(stored, seats) {
		return Hold{}, true, ErrIdempotencyKeyReused
	}
	sh.SeatIds = stored

	h, _, err := s.price(ctx, sh)
	return h, true, err
}

// price rebuilds a stored hold's total and per-seat prices from its tickets.
// Prices are fixed per seat, so this works whatever state the hold is in now.
func (s *Service) price(ctx context.Context, sh db.SeatHold) (Hold, []SeatPrice, error) {
	sh.SeatIds = slices.Clone(sh.SeatIds)
	sortUUIDs(sh.SeatIds)
	prices, err := s.q.GetSeatPrices(ctx, db.GetSeatPricesParams{EventID: sh.EventID, SeatIds: sh.SeatIds})
	if err != nil {
		return Hold{}, nil, fmt.Errorf("get seat prices: %w", err)
	}
	if len(prices) != len(sh.SeatIds) {
		return Hold{}, nil, fmt.Errorf("hold %s: found %d of %d tickets", sh.ID, len(prices), len(sh.SeatIds))
	}
	rows := make([]db.HoldTicketsRow, len(prices))
	seats := make([]SeatPrice, len(prices))
	for i, p := range prices {
		rows[i] = db.HoldTicketsRow(p)
		seats[i] = SeatPrice{SeatID: p.SeatID, PriceCents: p.PriceCents}
	}
	total, currency, err := sumPrices(rows)
	if err != nil {
		return Hold{}, nil, err
	}
	return toHold(sh, total, currency), seats, nil
}

// sumPrices adds up the ticket prices. Mixed currencies in one event is a data bug.
func sumPrices(rows []db.HoldTicketsRow) (int64, string, error) {
	var total int64
	var currency string
	for _, r := range rows {
		if currency != "" && r.Currency != currency {
			return 0, "", fmt.Errorf("mixed currencies in one hold: %s and %s", currency, r.Currency)
		}
		currency = r.Currency
		total += r.PriceCents
	}
	return total, currency, nil
}

func toHold(sh db.SeatHold, total int64, currency string) Hold {
	return Hold{
		ID:         sh.ID,
		EventID:    sh.EventID,
		SeatIDs:    sh.SeatIds,
		TotalCents: total,
		Currency:   currency,
		ExpiresAt:  sh.ExpiresAt.UTC(),
	}
}
