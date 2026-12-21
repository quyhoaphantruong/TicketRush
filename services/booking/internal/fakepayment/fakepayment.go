// Package fakepayment is a FAKE payment service: an in-memory stand-in for the payment
// service's internal API (booking.Payments), so the saga can run end to end without the
// payment service or a Stripe account.
//
// The real one is internal/paymentclient. main uses this fake only when
// DEV_FAKE_PAYMENTS=true. It keeps state in memory only: a restart forgets every payment,
// and each pod has its own. Never use it outside local development and tests.
//
// Nobody pays through it on their own: call Pay (the dev endpoint POST /dev/bookings/{id}/pay
// does) to play the part of a successful Stripe payment.
package fakepayment

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
)

// Payment statuses, as the real payment service will have them.
const (
	StatusPending   = "PENDING"
	StatusSucceeded = "SUCCEEDED"
	StatusCancelled = "CANCELLED"
	StatusRefunded  = "REFUNDED"
)

var (
	// ErrPaymentCancelled: Pay on a payment that was cancelled (the timer or the user won).
	ErrPaymentCancelled = errors.New("payment was cancelled")
	// ErrNoPayment: Pay or RefundPayment for a booking that never created a payment.
	ErrNoPayment = errors.New("no payment for this booking")
	// ErrNotPaid: RefundPayment on a payment that never succeeded.
	ErrNotPaid = errors.New("payment not paid")
)

// Payment is what the fake remembers per booking.
type Payment struct {
	BookingID    uuid.UUID
	AmountCents  int64
	Currency     string
	Status       string
	ClientSecret string
}

// Payments is the fake. The zero value is not usable; call New.
type Payments struct {
	mu       sync.Mutex
	payments map[uuid.UUID]*Payment
}

var _ booking.Payments = (*Payments)(nil)

func New() *Payments {
	return &Payments{payments: make(map[uuid.UUID]*Payment)}
}

// CreatePayment is keyed by booking: a second call returns the first payment's secret.
func (p *Payments) CreatePayment(_ context.Context, bookingID uuid.UUID, amountCents int64, currency string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pay, ok := p.payments[bookingID]; ok {
		return pay.ClientSecret, nil
	}
	pay := &Payment{
		BookingID: bookingID, AmountCents: amountCents, Currency: currency, Status: StatusPending,
		ClientSecret: "fake_secret_" + uuid.NewString(), // shaped like nothing real, on purpose
	}
	p.payments[bookingID] = pay
	return pay.ClientSecret, nil
}

// CancelPayment stops a payment that hasn't succeeded. A booking with no payment yet
// (CreatePayment never ran) is recorded as cancelled, so a later CreatePayment can't revive it.
func (p *Payments) CancelPayment(_ context.Context, bookingID uuid.UUID) (booking.CancelResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pay, ok := p.payments[bookingID]
	if !ok {
		p.payments[bookingID] = &Payment{BookingID: bookingID, Status: StatusCancelled}
		return booking.PaymentCancelled, nil
	}
	switch pay.Status {
	case StatusSucceeded, StatusRefunded:
		return booking.PaymentAlreadyPaid, nil
	}
	pay.Status = StatusCancelled
	return booking.PaymentCancelled, nil
}

// RefundPayment refunds at once. The real service only starts the refund and sends
// PaymentRefunded later; the fake sends nothing, so bookings stay CANCELLED.
func (p *Payments) RefundPayment(_ context.Context, bookingID uuid.UUID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pay, ok := p.payments[bookingID]
	switch {
	case !ok:
		return ErrNoPayment
	case pay.Status == StatusRefunded:
		return nil
	case pay.Status != StatusSucceeded:
		return ErrNotPaid
	}
	pay.Status = StatusRefunded
	return nil
}

// Pay plays Stripe: the user paid. Paying twice is fine; paying a cancelled payment is not.
func (p *Payments) Pay(bookingID uuid.UUID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pay, ok := p.payments[bookingID]
	switch {
	case !ok:
		return ErrNoPayment
	case pay.Status == StatusCancelled:
		return ErrPaymentCancelled
	case pay.Status == StatusPending:
		pay.Status = StatusSucceeded
	}
	return nil
}

// Get returns a copy of the payment, for tests and debugging.
func (p *Payments) Get(bookingID uuid.UUID) (Payment, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pay, ok := p.payments[bookingID]
	if !ok {
		return Payment{}, false
	}
	return *pay, true
}
