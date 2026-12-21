package payment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/db"
)

// Service runs payments. Safe for concurrent use and for several pods.
type Service struct {
	pool   *pgxpool.Pool
	stripe Stripe
	log    *slog.Logger
}

func NewService(pool *pgxpool.Pool, stripe Stripe, log *slog.Logger) *Service {
	return &Service{pool: pool, stripe: stripe, log: log}
}

// Create starts the booking's payment and returns the PaymentIntent's client_secret.
// A second call for the same booking returns the same secret.
//
// Order, so that a crash anywhere is safe to retry:
//  1. claim the payments row (PENDING, no PaymentIntent yet)
//  2. create the PaymentIntent, idempotency key = booking ID
//  3. record its ID and client_secret
//
// A crash after 2 means the retry gets the same PaymentIntent from Stripe in step 2.
func (s *Service) Create(ctx context.Context, bookingID uuid.UUID, amountCents int64, currency string) (string, error) {
	currency = strings.ToUpper(currency)
	if bookingID == uuid.Nil || amountCents <= 0 || !isCurrency(currency) {
		return "", ErrInvalidInput
	}
	q := db.New(s.pool)
	p, err := q.ReservePayment(ctx, db.ReservePaymentParams{
		BookingID: bookingID, AmountCents: amountCents, Currency: currency,
		IdempotencyKey: bookingID.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		p, err = q.GetPaymentByBooking(ctx, bookingID)
	}
	if err != nil {
		return "", fmt.Errorf("reserve payment: %w", err)
	}
	switch {
	case p.Status == StatusCancelled:
		return "", ErrPaymentCancelled
	case p.AmountCents != amountCents || p.Currency != currency:
		return "", ErrAmountMismatch
	case p.ClientSecret != nil:
		return *p.ClientSecret, nil
	}

	intent, err := s.stripe.CreatePaymentIntent(ctx, CreateIntentInput{
		BookingID: bookingID, PaymentID: p.ID, AmountCents: amountCents, Currency: currency,
		IdempotencyKey: p.IdempotencyKey,
	})
	if err != nil {
		return "", fmt.Errorf("create payment intent: %w", err)
	}
	_, err = q.SetIntent(ctx, db.SetIntentParams{ID: p.ID, ProviderRef: &intent.ID, ClientSecret: &intent.ClientSecret})
	if errors.Is(err, pgx.ErrNoRows) {
		// CancelPayment won while Stripe was being called. Nobody has the secret yet, so
		// cancelling the PaymentIntent is tidy-up only; if it fails, the intent just lingers
		// unpaid in Stripe.
		if _, cerr := s.stripe.CancelPaymentIntent(ctx, intent.ID); cerr != nil {
			s.log.WarnContext(ctx, "cancel orphaned payment intent", "booking_id", bookingID, "intent", intent.ID, "err", cerr)
		}
		return "", ErrPaymentCancelled
	}
	if err != nil {
		return "", fmt.Errorf("record payment intent: %w", err)
	}
	return intent.ClientSecret, nil
}

// Cancel stops the booking's payment so the user can no longer pay, or answers
// AlreadyPaid if the money arrived first. A booking without a payment is recorded as
// cancelled, so a late Create can't start one.
func (s *Service) Cancel(ctx context.Context, bookingID uuid.UUID) (CancelResult, error) {
	if bookingID == uuid.Nil {
		return 0, ErrInvalidInput
	}
	q := db.New(s.pool)
	// A few rounds at most: each one only repeats because another call changed the row.
	for range 3 {
		p, err := q.GetPaymentByBooking(ctx, bookingID)
		if errors.Is(err, pgx.ErrNoRows) {
			_, err = q.InsertCancelledPayment(ctx, db.InsertCancelledPaymentParams{
				BookingID: bookingID, IdempotencyKey: bookingID.String(),
			})
			if errors.Is(err, pgx.ErrNoRows) {
				continue // Create claimed it meanwhile: read it again
			}
			if err != nil {
				return 0, fmt.Errorf("record cancelled payment: %w", err)
			}
			return Cancelled, nil
		}
		if err != nil {
			return 0, fmt.Errorf("get payment: %w", err)
		}

		switch p.Status {
		case StatusSucceeded, StatusRefunded:
			return AlreadyPaid, nil
		case StatusCancelled:
			return Cancelled, nil
		}

		if p.ProviderRef == nil {
			// Create hasn't recorded a PaymentIntent, so nobody can pay yet. If Create is
			// still running, its SetIntent now fails and it cancels the intent itself.
			n, err := q.MarkPaymentCancelledNoIntent(ctx, p.ID)
			if err != nil {
				return 0, fmt.Errorf("cancel payment: %w", err)
			}
			if n == 0 {
				continue // a PaymentIntent was recorded meanwhile
			}
			return Cancelled, nil
		}

		intent, err := s.stripe.CancelPaymentIntent(ctx, *p.ProviderRef)
		if err != nil {
			return 0, fmt.Errorf("cancel payment intent: %w", err)
		}
		switch intent.Status {
		case IntentCanceled:
			if _, err := q.MarkPaymentCancelled(ctx, p.ID); err != nil {
				return 0, fmt.Errorf("cancel payment: %w", err)
			}
			return Cancelled, nil
		case IntentSucceeded:
			// The webhook may not have arrived yet. Record the success now (with its
			// PaymentSucceeded event), so booking and this service agree.
			err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
				qtx := q.WithTx(tx)
				locked, err := qtx.GetPaymentForUpdate(ctx, p.ID)
				if err != nil {
					return err
				}
				_, err = recordSucceeded(ctx, qtx, locked)
				return err
			})
			if err != nil {
				return 0, fmt.Errorf("record succeeded payment: %w", err)
			}
			return AlreadyPaid, nil
		case IntentProcessing:
			return 0, ErrProcessing
		default:
			return 0, fmt.Errorf("cancel payment intent %s: unexpected status %q", intent.ID, intent.Status)
		}
	}
	return 0, fmt.Errorf("cancel payment for booking %s: the payment kept changing, try again", bookingID)
}

// Refund starts a full refund of the booking's payment. The result reaches booking as
// PaymentRefunded: written here if Stripe refunds at once (usual for cards), otherwise by
// the webhook when Stripe finishes. Calling it again changes nothing.
func (s *Service) Refund(ctx context.Context, bookingID uuid.UUID) error {
	if bookingID == uuid.Nil {
		return ErrInvalidInput
	}
	q := db.New(s.pool)
	p, err := q.GetPaymentByBooking(ctx, bookingID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrPaymentNotFound
	}
	if err != nil {
		return fmt.Errorf("get payment: %w", err)
	}
	switch p.Status {
	case StatusRefunded:
		return nil
	case StatusSucceeded:
	default:
		return ErrNotPaid
	}
	if r, err := q.GetRefundByPayment(ctx, p.ID); err == nil {
		if r.Status == RefundFailed {
			// Stripe refused the refund (e.g. the card was closed). A person must sort it out
			// in the Stripe dashboard; repeating the call won't change Stripe's answer.
			s.log.ErrorContext(ctx, "refund failed earlier; needs manual follow-up", "booking_id", bookingID, "refund_id", r.ID)
		}
		return nil // already started
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("get refund: %w", err)
	}
	if p.ProviderRef == nil {
		return fmt.Errorf("payment %s succeeded without a PaymentIntent ID", p.ID)
	}

	sr, err := s.stripe.CreateRefund(ctx, CreateRefundInput{
		BookingID: bookingID, PaymentIntentID: *p.ProviderRef, AmountCents: p.AmountCents,
		IdempotencyKey: "refund-" + bookingID.String(),
	})
	if err != nil {
		return fmt.Errorf("create refund: %w", err)
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		qtx := q.WithTx(tx)
		locked, err := qtx.GetPaymentForUpdate(ctx, p.ID)
		if err != nil {
			return err
		}
		r, err := upsertRefund(ctx, qtx, locked, sr.ID)
		if err != nil {
			return err
		}
		return s.applyRefundStatus(ctx, qtx, locked, r, sr.Status)
	})
	if err != nil {
		return fmt.Errorf("record refund: %w", err)
	}
	return nil
}

// upsertRefund returns the payment's refund row, creating it if needed, with its Stripe ID.
func upsertRefund(ctx context.Context, q *db.Queries, p db.Payment, stripeRefundID string) (db.Refund, error) {
	r, err := q.InsertRefund(ctx, db.InsertRefundParams{PaymentID: p.ID, AmountCents: p.AmountCents, ProviderRef: &stripeRefundID})
	if errors.Is(err, pgx.ErrNoRows) {
		if r, err = q.GetRefundByPayment(ctx, p.ID); err != nil {
			return r, fmt.Errorf("get refund: %w", err)
		}
		if r.ProviderRef == nil {
			if err := q.SetRefundProviderRef(ctx, db.SetRefundProviderRefParams{ID: r.ID, ProviderRef: &stripeRefundID}); err != nil {
				return r, fmt.Errorf("set refund ref: %w", err)
			}
		}
		return r, nil
	}
	if err != nil {
		return r, fmt.Errorf("insert refund: %w", err)
	}
	return r, nil
}

// applyRefundStatus records Stripe's refund status. Pending ones wait for the webhook.
func (s *Service) applyRefundStatus(ctx context.Context, q *db.Queries, p db.Payment, r db.Refund, stripeStatus string) error {
	switch stripeStatus {
	case StripeRefundSucceeded:
		_, err := recordRefundSucceeded(ctx, q, p, r)
		return err
	case StripeRefundFailed, StripeRefundCanceled:
		n, err := q.MarkRefundFailed(ctx, r.ID)
		if err == nil && n > 0 {
			s.log.ErrorContext(ctx, "refund failed; needs manual follow-up in Stripe",
				"booking_id", p.BookingID, "refund_id", r.ID, "stripe_status", stripeStatus)
		}
		return err
	}
	return nil
}

func isCurrency(c string) bool {
	if len(c) != 3 {
		return false
	}
	for _, r := range c {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}
