// Package payment is the payment service's core: one Stripe payment per booking, its
// refund, and the events booking's saga waits for (docs/adr/saga.md).
//
// Booking calls Create, Cancel and Refund over the internal API. Each is keyed by the
// booking ID and safe to repeat. They follow the saga's rule: call Stripe first, then
// record the answer; Stripe's idempotency keys make a repeated call return the first
// result. The money's real outcome arrives later through Stripe's webhook
// (HandleWebhook), which records it and writes PaymentSucceeded / PaymentFailed /
// PaymentRefunded to the outbox in one transaction.
package payment

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

// Payment statuses (the payments.status column).
const (
	StatusPending   = "PENDING"
	StatusSucceeded = "SUCCEEDED"
	StatusFailed    = "FAILED" // a card was declined; not final, the user may try another
	StatusCancelled = "CANCELLED"
	StatusRefunded  = "REFUNDED"
)

// Refund statuses (the refunds.status column).
const (
	RefundPending   = "PENDING"
	RefundSucceeded = "SUCCEEDED"
	RefundFailed    = "FAILED"
)

var (
	// ErrInvalidInput: a missing booking ID, an amount <= 0 or a currency that isn't 3 letters.
	ErrInvalidInput = errors.New("invalid payment request")
	// ErrPaymentCancelled: CreatePayment for a booking whose payment was cancelled.
	ErrPaymentCancelled = errors.New("payment was cancelled")
	// ErrAmountMismatch: CreatePayment again for a booking, with another amount or currency.
	ErrAmountMismatch = errors.New("payment already exists with a different amount or currency")
	// ErrPaymentNotFound: RefundPayment for a booking that never created a payment.
	ErrPaymentNotFound = errors.New("no payment for this booking")
	// ErrNotPaid: RefundPayment for a payment that hasn't succeeded.
	ErrNotPaid = errors.New("payment has not succeeded")
	// ErrProcessing: CancelPayment while Stripe is still processing the payment. Try again.
	ErrProcessing = errors.New("payment is still processing")

	// ErrProviderUnavailable wraps a Stripe call that failed in a way that may pass
	// (network, timeout, 5xx, rate limit). Safe to retry.
	ErrProviderUnavailable = errors.New("payment provider unavailable")
	// ErrProviderRejected wraps a Stripe call that Stripe refused (a 4xx such as an amount
	// below Stripe's minimum). Retrying the same call won't help.
	ErrProviderRejected = errors.New("payment provider rejected the request")
)

// CancelResult is Cancel's answer.
type CancelResult int

const (
	// Cancelled: the user can no longer pay.
	Cancelled CancelResult = iota + 1
	// AlreadyPaid: the money arrived first. Booking carries on as paid.
	AlreadyPaid
)

// ---------- Stripe port ----------

// PaymentIntent statuses we act on (Stripe's names).
const (
	IntentSucceeded  = "succeeded"
	IntentCanceled   = "canceled"
	IntentProcessing = "processing"
)

// Refund statuses we act on (Stripe's names).
const (
	StripeRefundSucceeded = "succeeded"
	StripeRefundFailed    = "failed"
	StripeRefundCanceled  = "canceled"
)

// Intent is the part of a Stripe PaymentIntent the service uses.
type Intent struct {
	ID           string // pi_...
	ClientSecret string
	Status       string // Stripe's status, e.g. "requires_payment_method", "succeeded"
}

// StripeRefund is the part of a Stripe Refund the service uses.
type StripeRefund struct {
	ID     string // re_...
	Status string // Stripe's status, e.g. "pending", "succeeded"
}

// CreateIntentInput is what CreatePaymentIntent sends to Stripe.
type CreateIntentInput struct {
	BookingID      uuid.UUID
	PaymentID      uuid.UUID
	AmountCents    int64
	Currency       string // ISO 4217, upper case
	IdempotencyKey string // the booking ID: a retry gets the same PaymentIntent back
}

// CreateRefundInput is what CreateRefund sends to Stripe.
type CreateRefundInput struct {
	BookingID       uuid.UUID
	PaymentIntentID string
	AmountCents     int64
	IdempotencyKey  string
}

// Stripe is the part of Stripe's API the service calls. stripeclient implements it with
// stripe-go; tests use fakes, so no test ever talks to Stripe.
//
// Errors wrap ErrProviderUnavailable or ErrProviderRejected.
type Stripe interface {
	// CreatePaymentIntent creates a PaymentIntent. The same IdempotencyKey returns the
	// same PaymentIntent (for 24 hours).
	CreatePaymentIntent(ctx context.Context, in CreateIntentInput) (Intent, error)
	// CancelPaymentIntent cancels a PaymentIntent. If it can no longer be cancelled
	// (it succeeded, or is processing), it returns its current state and no error.
	CancelPaymentIntent(ctx context.Context, id string) (Intent, error)
	// CreateRefund refunds a PaymentIntent. The same IdempotencyKey returns the same refund.
	CreateRefund(ctx context.Context, in CreateRefundInput) (StripeRefund, error)
}

// ---------- webhook events ----------

// Stripe event types the webhook handles. Others are acknowledged and ignored.
const (
	EventIntentSucceeded     = "payment_intent.succeeded"
	EventIntentPaymentFailed = "payment_intent.payment_failed"
	EventIntentCanceled      = "payment_intent.canceled"
	EventRefundCreated       = "refund.created"
	EventRefundUpdated       = "refund.updated"
	EventRefundFailed        = "refund.failed"
	EventChargeRefundUpdated = "charge.refund.updated" // older name of refund.updated
)

// WebhookEvent is a verified Stripe event, reduced to what the service needs.
type WebhookEvent struct {
	ID   string // evt_...: the dedupe key in processed_messages
	Type string
	// ObjectID is the PaymentIntent (pi_...) or Refund (re_...) the event is about.
	ObjectID string
	// Status is the object's Stripe status.
	Status string
	// PaymentIntentID is the PaymentIntent: ObjectID for payment_intent.*, the refunded
	// one for refund events.
	PaymentIntentID string
	// BookingID comes from the object's metadata, which this service sets. It finds the
	// payment when Stripe's answer arrives before the Stripe ID was recorded.
	BookingID string
}

// IsIntentEvent reports whether t is a payment_intent.* type the service handles.
func IsIntentEvent(t string) bool {
	switch t {
	case EventIntentSucceeded, EventIntentPaymentFailed, EventIntentCanceled:
		return true
	}
	return false
}

// IsRefundEvent reports whether t is a refund event type the service handles.
func IsRefundEvent(t string) bool {
	switch t {
	case EventRefundCreated, EventRefundUpdated, EventRefundFailed, EventChargeRefundUpdated:
		return true
	}
	return false
}
