// Package booking is the booking service's core: bookings, and the purchase saga that
// booking orchestrates (docs/adr/saga.md).
//
// The saga state is the bookings row. Every step follows the ADR's rule: call the other
// service first, then record the result in one local transaction (compare-and-set on the
// status, plus the outbox row, plus processed_messages when an event caused it). A crash
// between the call and the record just means the step runs again, which is safe because
// every call is idempotent.
package booking

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// Booking statuses. See the state table in docs/adr/saga.md.
const (
	StatusPendingPayment = "PENDING_PAYMENT"
	StatusConfirmed      = "CONFIRMED"
	StatusCancelled      = "CANCELLED"
	StatusExpired        = "EXPIRED"
	StatusRefunded       = "REFUNDED"
)

// Page sizes for List.
const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

var (
	// ErrHoldNotFound: no such hold, or it belongs to another user (the API answers 404 for both).
	ErrHoldNotFound = errors.New("hold not found")
	// ErrHoldExpired: the hold is not ACTIVE any more, or its 10 minutes are over.
	ErrHoldExpired = errors.New("hold expired")
	// ErrHoldAlreadyUsed: a booking already exists for this hold.
	ErrHoldAlreadyUsed = errors.New("hold already used by a booking")
	// ErrIdempotencyKeyReused: same user and key, but a different hold.
	ErrIdempotencyKeyReused = errors.New("idempotency key reused with a different request")
	// ErrBookingNotFound: no such booking, or another user's.
	ErrBookingNotFound = errors.New("booking not found")
	// ErrNotCancellable: the booking has expired, so there is nothing to cancel.
	ErrNotCancellable = errors.New("booking cannot be cancelled")
	// ErrInvalidCursor: the cursor is not one this service handed out.
	ErrInvalidCursor = errors.New("invalid cursor")
	// ErrUnavailable wraps a failed call to inventory or payment (timeout, down, ...).
	// The booking is left in a known state; the client or the re-driver tries again.
	ErrUnavailable = errors.New("a dependency is unavailable")
)

// Booking is a booking with its seats.
type Booking struct {
	ID         uuid.UUID
	UserID     uuid.UUID
	EventID    uuid.UUID
	HoldID     uuid.UUID
	Status     string
	TotalCents int64
	Currency   string
	ExpiresAt  time.Time
	CreatedAt  time.Time
	Items      []Item
}

// Item is one seat of a booking, at the price inventory gave for it.
type Item struct {
	SeatID     uuid.UUID
	PriceCents int64
}

// ---------- ports ----------

// HoldStatus mirrors inventory's hold statuses.
type HoldStatus string

const (
	HoldActive    HoldStatus = "ACTIVE"
	HoldConfirmed HoldStatus = "CONFIRMED"
	HoldReleased  HoldStatus = "RELEASED"
	HoldExpired   HoldStatus = "EXPIRED"
)

// Hold is what inventory's GetHold returns.
type Hold struct {
	ID         uuid.UUID
	UserID     uuid.UUID
	EventID    uuid.UUID
	Status     HoldStatus
	ExpiresAt  time.Time
	Currency   string
	TotalCents int64
	Seats      []Item
}

// ConfirmResult is ConfirmHold's answer.
type ConfirmResult int

const (
	// Confirmed: every seat is BOOKED for this booking.
	Confirmed ConfirmResult = iota + 1
	// SeatsLost: some seat belongs to someone else. Nothing was booked: refund.
	SeatsLost
)

// ErrHoldConfirmed is ReleaseHold's answer for a hold that is already booked.
var ErrHoldConfirmed = errors.New("hold is confirmed")

// Inventory is the inventory service's internal API. Every call is safe to repeat.
// inventoryclient implements it over connect/gRPC.
type Inventory interface {
	// GetHold returns ErrHoldNotFound if there is no such hold.
	GetHold(ctx context.Context, holdID uuid.UUID) (Hold, error)
	ConfirmHold(ctx context.Context, holdID, bookingID uuid.UUID) (ConfirmResult, error)
	// ReleaseHold returns ErrHoldNotFound or ErrHoldConfirmed. A hold already released
	// or expired is fine.
	ReleaseHold(ctx context.Context, holdID, userID uuid.UUID) error
}

// CancelResult is CancelPayment's answer.
type CancelResult int

const (
	// PaymentCancelled: the user can no longer pay.
	PaymentCancelled CancelResult = iota + 1
	// PaymentAlreadyPaid: too late, the money arrived. Carry on as paid.
	PaymentAlreadyPaid
)

// Payments is the payment service's internal API, keyed by booking ID: a second call
// returns the first result. paymentclient implements it over connect/gRPC; fakepayment
// implements it in memory for local development (DEV_FAKE_PAYMENTS=true).
type Payments interface {
	CreatePayment(ctx context.Context, bookingID uuid.UUID, amountCents int64, currency string) (clientSecret string, err error)
	CancelPayment(ctx context.Context, bookingID uuid.UUID) (CancelResult, error)
	// RefundPayment starts a refund. The result comes later as PaymentRefunded.
	RefundPayment(ctx context.Context, bookingID uuid.UUID) error
}
