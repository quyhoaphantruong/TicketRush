package payment

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/db"
)

// HandleWebhook applies one verified Stripe event, in ONE transaction: mark the event ID
// processed, update the payment or refund, and write the payment event to the outbox. A
// redelivered event (same ID) changes nothing. An event about a PaymentIntent this service
// didn't create (e.g. `stripe trigger`) is acknowledged and ignored.
//
// A returned error means "not handled": the webhook answers 500 and Stripe sends it again.
func (s *Service) HandleWebhook(ctx context.Context, ev WebhookEvent) error {
	if ev.ID == "" {
		return errors.New("stripe event without an id")
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		n, err := q.TryMarkProcessed(ctx, ev.ID)
		if err != nil {
			return fmt.Errorf("mark processed: %w", err)
		}
		if n == 0 {
			s.log.InfoContext(ctx, "duplicate stripe event skipped", "stripe_event", ev.ID, "type", ev.Type)
			return nil
		}
		switch {
		case IsIntentEvent(ev.Type):
			return s.handleIntentEvent(ctx, q, ev)
		case IsRefundEvent(ev.Type):
			return s.handleRefundEvent(ctx, q, ev)
		}
		return nil
	})
}

func (s *Service) handleIntentEvent(ctx context.Context, q *db.Queries, ev WebhookEvent) error {
	p, ok, err := s.findPayment(ctx, q, ev)
	if err != nil || !ok {
		return err
	}
	switch ev.Type {
	case EventIntentSucceeded:
		moved, err := recordSucceeded(ctx, q, p)
		if err == nil && !moved && p.Status == StatusCancelled {
			// Stripe can't take money for a cancelled PaymentIntent, so this means our record
			// and Stripe disagree. Never lose that silently.
			s.log.ErrorContext(ctx, "payment succeeded in Stripe but is CANCELLED here; needs manual refund",
				"booking_id", p.BookingID, "payment_id", p.ID, "intent", ev.PaymentIntentID)
		}
		return err
	case EventIntentPaymentFailed:
		n, err := q.MarkPaymentFailed(ctx, p.ID)
		if err != nil || n == 0 {
			return err
		}
		return insertOutbox(ctx, q, EventPaymentFailed, p, StatusFailed, nil)
	case EventIntentCanceled:
		_, err := q.MarkPaymentCancelled(ctx, p.ID) // no event: booking cancelled it itself
		return err
	}
	return nil
}

// findPayment finds and locks the payment a payment_intent event is about: by PaymentIntent
// ID, or, if that isn't recorded yet, by the booking ID in the metadata.
func (s *Service) findPayment(ctx context.Context, q *db.Queries, ev WebhookEvent) (db.Payment, bool, error) {
	intentID := ev.PaymentIntentID
	p, err := q.GetPaymentByProviderRef(ctx, &intentID)
	if errors.Is(err, pgx.ErrNoRows) {
		bookingID, perr := uuid.Parse(ev.BookingID)
		if perr != nil || intentID == "" {
			s.log.InfoContext(ctx, "stripe event for a payment intent we don't know; ignored", "stripe_event", ev.ID, "intent", intentID)
			return p, false, nil
		}
		p, err = q.GetPaymentByBooking(ctx, bookingID)
		if errors.Is(err, pgx.ErrNoRows) {
			s.log.InfoContext(ctx, "stripe event for a booking we don't know; ignored", "stripe_event", ev.ID, "booking_id", bookingID)
			return p, false, nil
		}
		if err != nil {
			return p, false, fmt.Errorf("get payment by booking: %w", err)
		}
		if p.ProviderRef != nil && *p.ProviderRef != intentID {
			s.log.ErrorContext(ctx, "stripe event for a second payment intent of a booking; needs manual check",
				"stripe_event", ev.ID, "booking_id", bookingID, "intent", intentID, "recorded_intent", *p.ProviderRef)
			return p, false, nil
		}
		if p.ProviderRef == nil {
			if err := q.AttachProviderRef(ctx, db.AttachProviderRefParams{ID: p.ID, ProviderRef: &intentID}); err != nil {
				return p, false, fmt.Errorf("attach payment intent: %w", err)
			}
		}
	} else if err != nil {
		return p, false, fmt.Errorf("get payment by intent: %w", err)
	}
	p, err = q.GetPaymentForUpdate(ctx, p.ID)
	if err != nil {
		return p, false, fmt.Errorf("lock payment: %w", err)
	}
	return p, true, nil
}

func (s *Service) handleRefundEvent(ctx context.Context, q *db.Queries, ev WebhookEvent) error {
	refundID := ev.ObjectID
	var p db.Payment
	r, err := q.GetRefundByProviderRef(ctx, &refundID)
	switch {
	case err == nil:
		if p, err = q.GetPaymentForUpdate(ctx, r.PaymentID); err != nil {
			return fmt.Errorf("lock payment: %w", err)
		}
	case errors.Is(err, pgx.ErrNoRows):
		// Stripe answered before RefundPayment recorded the refund: find it by payment.
		var ok bool
		p, ok, err = s.findPayment(ctx, q, ev)
		if err != nil || !ok {
			return err
		}
		if p.Status != StatusSucceeded && p.Status != StatusRefunded {
			s.log.ErrorContext(ctx, "refund event for a payment that isn't paid; ignored",
				"stripe_event", ev.ID, "payment_id", p.ID, "status", p.Status)
			return nil
		}
		if r, err = upsertRefund(ctx, q, p, refundID); err != nil {
			return err
		}
	default:
		return fmt.Errorf("get refund: %w", err)
	}
	return s.applyRefundStatus(ctx, q, p, r, ev.Status)
}
