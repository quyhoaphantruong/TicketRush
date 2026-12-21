package booking

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/db"
)

// Service implements the REST use cases, the saga steps and the re-driver's batch.
type Service struct {
	pool *pgxpool.Pool
	q    *db.Queries
	inv  Inventory
	pay  Payments
	log  *slog.Logger
}

func NewService(pool *pgxpool.Pool, inv Inventory, pay Payments, log *slog.Logger) *Service {
	return &Service{pool: pool, q: db.New(pool), inv: inv, pay: pay, log: log}
}

// CreateInput is POST /bookings. Prices never come from the client: they come from GetHold.
type CreateInput struct {
	UserID         uuid.UUID
	HoldID         uuid.UUID
	IdempotencyKey string
}

// Created is the booking plus the secret the frontend gives to Stripe's payment form.
// ClientSecret is empty when the booking is no longer PENDING_PAYMENT (a late replay).
type Created struct {
	Booking      Booking
	ClientSecret string
}

// Create turns a hold into a PENDING_PAYMENT booking and starts the payment.
//
// Order (ADR: call first, then record): GetHold, then the local transaction that saves the
// booking, then CreatePayment, which is keyed by the booking ID and so needs it to exist.
// If CreatePayment fails the booking stays PENDING_PAYMENT: the client retries with the
// same Idempotency-Key (which calls CreatePayment again), or the 10-minute timer expires it.
func (s *Service) Create(ctx context.Context, in CreateInput) (Created, error) {
	if c, found, err := s.byKey(ctx, in); found || err != nil {
		return c, err
	}

	h, err := s.inv.GetHold(ctx, in.HoldID)
	switch {
	case errors.Is(err, ErrHoldNotFound):
		return Created{}, ErrHoldNotFound
	case err != nil:
		return Created{}, unavailable("inventory GetHold", err)
	case h.UserID != in.UserID:
		return Created{}, ErrHoldNotFound // don't reveal other users' holds
	}
	// Checked before the status: a hold we already booked is CONFIRMED or RELEASED by now,
	// and "already used" is the more useful answer than "expired".
	if _, err := s.q.GetBookingByHoldID(ctx, h.ID); err == nil {
		return s.holdUsed(ctx, in)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return Created{}, err
	}
	switch {
	case h.Status == HoldConfirmed:
		return s.holdUsed(ctx, in)
	case h.Status != HoldActive, !time.Now().Before(h.ExpiresAt):
		return Created{}, ErrHoldExpired
	case len(h.Seats) == 0:
		return Created{}, fmt.Errorf("hold %s has no seats", h.ID)
	}

	row, err := s.insert(ctx, in, h)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "bookings_user_idempotency_key", "bookings_hold_id_key":
			return s.holdUsed(ctx, in)
		}
	}
	if err != nil {
		return Created{}, err
	}

	secret, err := s.pay.CreatePayment(ctx, row.ID, row.TotalCents, row.Currency)
	if err != nil {
		return Created{}, unavailable("payment CreatePayment", err)
	}
	b, err := s.withItems(ctx, row)
	return Created{Booking: b, ClientSecret: secret}, err
}

// byKey finds the booking this user already made with this Idempotency-Key, and answers
// with it (found=true).
func (s *Service) byKey(ctx context.Context, in CreateInput) (c Created, found bool, err error) {
	row, err := s.q.GetBookingByIdempotencyKey(ctx, db.GetBookingByIdempotencyKeyParams{
		UserID: in.UserID, IdempotencyKey: in.IdempotencyKey,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Created{}, false, nil
	}
	if err != nil {
		return Created{}, false, err
	}
	c, err = s.replay(ctx, row, in)
	return c, true, err
}

// holdUsed: the hold already has a booking. If a concurrent request with the same key
// made it (it won the race), this is a replay; otherwise HOLD_ALREADY_USED.
func (s *Service) holdUsed(ctx context.Context, in CreateInput) (Created, error) {
	if c, found, err := s.byKey(ctx, in); found || err != nil {
		return c, err
	}
	return Created{}, ErrHoldAlreadyUsed
}

func (s *Service) insert(ctx context.Context, in CreateInput, h Hold) (db.Booking, error) {
	var row db.Booking
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		var err error
		row, err = q.InsertBooking(ctx, db.InsertBookingParams{
			ID:             uuid.New(),
			UserID:         in.UserID,
			EventID:        h.EventID,
			HoldID:         h.ID,
			TotalCents:     h.TotalCents,
			Currency:       h.Currency,
			IdempotencyKey: in.IdempotencyKey,
			ExpiresAt:      h.ExpiresAt, // the booking's timer is the hold's 10 minutes
		})
		if err != nil {
			return err
		}
		for _, st := range h.Seats {
			if err := q.InsertBookingItem(ctx, db.InsertBookingItemParams{
				BookingID: row.ID, SeatID: st.SeatID, PriceCents: st.PriceCents,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return row, err
}

// replay answers a repeated POST /bookings with the booking it created the first time.
// CreatePayment is keyed by the booking, so calling it again returns the same secret.
func (s *Service) replay(ctx context.Context, row db.Booking, in CreateInput) (Created, error) {
	if row.HoldID != in.HoldID {
		return Created{}, ErrIdempotencyKeyReused
	}
	var secret string
	if row.Status == StatusPendingPayment {
		var err error
		if secret, err = s.pay.CreatePayment(ctx, row.ID, row.TotalCents, row.Currency); err != nil {
			return Created{}, unavailable("payment CreatePayment", err)
		}
	}
	b, err := s.withItems(ctx, row)
	return Created{Booking: b, ClientSecret: secret}, err
}

// Get returns one of the user's bookings. Another user's booking is ErrBookingNotFound.
func (s *Service) Get(ctx context.Context, userID, id uuid.UUID) (Booking, error) {
	row, err := s.q.GetBooking(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.UserID != userID) {
		return Booking{}, ErrBookingNotFound
	}
	if err != nil {
		return Booking{}, err
	}
	return s.withItems(ctx, row)
}

// ListInput is GET /bookings. EventID is optional (uuid.Nil means all events).
type ListInput struct {
	UserID  uuid.UUID
	EventID uuid.UUID
	Limit   int
	Cursor  string
}

// Page is one page of bookings, newest first. NextCursor is empty on the last page.
type Page struct {
	Items      []Booking
	NextCursor string
}

func (s *Service) List(ctx context.Context, in ListInput) (Page, error) {
	if in.Limit < 1 || in.Limit > MaxPageSize {
		in.Limit = DefaultPageSize
	}
	arg := db.ListUserBookingsParams{UserID: in.UserID, PageSize: int32(in.Limit + 1)} // +1 to see if there is more
	if in.EventID != uuid.Nil {
		arg.EventID = uuid.NullUUID{UUID: in.EventID, Valid: true}
	}
	if in.Cursor != "" {
		c, err := decodeCursor(in.Cursor)
		if err != nil {
			return Page{}, err
		}
		arg.AfterCreatedAt = &c.CreatedAt
		arg.AfterID = uuid.NullUUID{UUID: c.ID, Valid: true}
	}
	rows, err := s.q.ListUserBookings(ctx, arg)
	if err != nil {
		return Page{}, err
	}
	var page Page
	if len(rows) > in.Limit {
		rows = rows[:in.Limit]
		last := rows[len(rows)-1]
		page.NextCursor = encodeCursor(cursor{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	page.Items, err = s.withItemsMany(ctx, rows)
	return page, err
}

func (s *Service) withItems(ctx context.Context, row db.Booking) (Booking, error) {
	bs, err := s.withItemsMany(ctx, []db.Booking{row})
	if err != nil {
		return Booking{}, err
	}
	return bs[0], nil
}

// withItemsMany loads the seats of every booking in one query.
func (s *Service) withItemsMany(ctx context.Context, rows []db.Booking) ([]Booking, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	items, err := s.q.ListBookingItems(ctx, ids)
	if err != nil {
		return nil, err
	}
	byBooking := make(map[uuid.UUID][]Item, len(rows))
	for _, it := range items {
		byBooking[it.BookingID] = append(byBooking[it.BookingID], Item{SeatID: it.SeatID, PriceCents: it.PriceCents})
	}
	out := make([]Booking, len(rows))
	for i, r := range rows {
		out[i] = Booking{
			ID: r.ID, UserID: r.UserID, EventID: r.EventID, HoldID: r.HoldID, Status: r.Status,
			TotalCents: r.TotalCents, Currency: r.Currency, ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt,
			Items: byBooking[r.ID],
		}
	}
	return out, nil
}

// unavailable marks a failed call to another service, keeping the cause for errors.Is.
func unavailable(call string, err error) error {
	return fmt.Errorf("%s: %w: %w", call, ErrUnavailable, err)
}
