package fakepayment_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/fakepayment"
)

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	p := fakepayment.New()
	id := uuid.New()

	s1, _ := p.CreatePayment(ctx, id, 10000, "USD")
	s2, _ := p.CreatePayment(ctx, id, 10000, "USD")
	if s1 == "" || s1 != s2 {
		t.Fatalf("secrets %q %q: want the same, non-empty", s1, s2)
	}
	if err := p.RefundPayment(ctx, id); !errors.Is(err, fakepayment.ErrNotPaid) {
		t.Fatalf("refund unpaid: err = %v", err)
	}
	if err := p.Pay(id); err != nil {
		t.Fatal(err)
	}
	if r, _ := p.CancelPayment(ctx, id); r != booking.PaymentAlreadyPaid {
		t.Fatalf("cancel paid = %v", r)
	}
	if err := p.RefundPayment(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := p.RefundPayment(ctx, id); err != nil {
		t.Fatalf("second refund: %v", err)
	}
	if pay, _ := p.Get(id); pay.Status != fakepayment.StatusRefunded {
		t.Fatalf("status = %s", pay.Status)
	}
}

func TestCancelBeforePay(t *testing.T) {
	ctx := context.Background()
	p := fakepayment.New()
	id := uuid.New()
	_, _ = p.CreatePayment(ctx, id, 100, "USD")
	if r, _ := p.CancelPayment(ctx, id); r != booking.PaymentCancelled {
		t.Fatalf("cancel = %v", r)
	}
	if r, _ := p.CancelPayment(ctx, id); r != booking.PaymentCancelled {
		t.Fatalf("cancel again = %v", r)
	}
	if err := p.Pay(id); !errors.Is(err, fakepayment.ErrPaymentCancelled) {
		t.Fatalf("pay after cancel: err = %v", err)
	}

	// Cancelled before CreatePayment ever ran: it can't be paid later either.
	other := uuid.New()
	if r, _ := p.CancelPayment(ctx, other); r != booking.PaymentCancelled {
		t.Fatalf("cancel unknown = %v", r)
	}
	_, _ = p.CreatePayment(ctx, other, 100, "USD")
	if err := p.Pay(other); !errors.Is(err, fakepayment.ErrPaymentCancelled) {
		t.Fatalf("pay after early cancel: err = %v", err)
	}
	if err := p.Pay(uuid.New()); !errors.Is(err, fakepayment.ErrNoPayment) {
		t.Fatalf("pay unknown: err = %v", err)
	}
}
