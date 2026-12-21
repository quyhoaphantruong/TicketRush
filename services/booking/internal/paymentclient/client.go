// Package paymentclient implements booking.Payments with the generated connect client for
// the payment service's internal API (api/proto/payment/v1), speaking real gRPC over
// unencrypted HTTP/2 (h2c), like inventoryclient.
package paymentclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	paymentv1 "github.com/quyhoaphantruong/TicketRush/api/gen/payment/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/payment/v1/paymentv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
)

// Defaults. Payment waits on Stripe, so its timeout is longer than inventory's.
const (
	DefaultTimeout  = 5 * time.Second
	DefaultAttempts = 3
)

var (
	// ErrNoPayment: RefundPayment for a booking that never created a payment (NOT_FOUND).
	ErrNoPayment = errors.New("no payment for this booking")
	// ErrRefused: payment refused the call in the current state (FAILED_PRECONDITION): the
	// payment was cancelled, isn't paid (refund), or Stripe rejected the request. Retrying
	// the same call won't help.
	ErrRefused = errors.New("payment refused the call")
)

// Client calls payment. Every call is keyed by booking ID, so a failed attempt is simply repeated.
type Client struct {
	rpc      paymentv1connect.PaymentServiceClient
	timeout  time.Duration
	attempts int
	backoff  time.Duration
}

var _ booking.Payments = (*Client)(nil)

// New returns a client for baseURL, e.g. "http://payment:9090".
func New(baseURL string) *Client {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true) // gRPC needs HTTP/2; inside the cluster it is not TLS (yet)
	httpClient := &http.Client{Transport: &http.Transport{Protocols: p}}
	return &Client{
		rpc:      paymentv1connect.NewPaymentServiceClient(httpClient, baseURL, connect.WithGRPC()),
		timeout:  DefaultTimeout,
		attempts: DefaultAttempts,
		backoff:  100 * time.Millisecond,
	}
}

func (c *Client) CreatePayment(ctx context.Context, bookingID uuid.UUID, amountCents int64, currency string) (string, error) {
	var res *connect.Response[paymentv1.CreatePaymentResponse]
	err := c.call(ctx, func(ctx context.Context) (err error) {
		res, err = c.rpc.CreatePayment(ctx, connect.NewRequest(&paymentv1.CreatePaymentRequest{
			BookingId: bookingID.String(), AmountCents: amountCents, Currency: currency,
		}))
		return err
	})
	if err != nil {
		return "", mapError("CreatePayment", err)
	}
	if res.Msg.GetClientSecret() == "" {
		return "", errors.New("CreatePayment: empty client_secret")
	}
	return res.Msg.GetClientSecret(), nil
}

func (c *Client) CancelPayment(ctx context.Context, bookingID uuid.UUID) (booking.CancelResult, error) {
	var res *connect.Response[paymentv1.CancelPaymentResponse]
	err := c.call(ctx, func(ctx context.Context) (err error) {
		res, err = c.rpc.CancelPayment(ctx, connect.NewRequest(&paymentv1.CancelPaymentRequest{BookingId: bookingID.String()}))
		return err
	})
	if err != nil {
		return 0, mapError("CancelPayment", err)
	}
	switch res.Msg.GetResult() {
	case paymentv1.CancelPaymentResult_CANCEL_PAYMENT_RESULT_CANCELLED:
		return booking.PaymentCancelled, nil
	case paymentv1.CancelPaymentResult_CANCEL_PAYMENT_RESULT_ALREADY_PAID:
		return booking.PaymentAlreadyPaid, nil
	}
	return 0, fmt.Errorf("CancelPayment: unknown result %v", res.Msg.GetResult())
}

func (c *Client) RefundPayment(ctx context.Context, bookingID uuid.UUID) error {
	err := c.call(ctx, func(ctx context.Context) error {
		_, err := c.rpc.RefundPayment(ctx, connect.NewRequest(&paymentv1.RefundPaymentRequest{BookingId: bookingID.String()}))
		return err
	})
	if err != nil {
		return mapError("RefundPayment", err)
	}
	return nil
}

// call runs fn with a per-attempt timeout, retrying only errors that may pass (payment or
// Stripe down, slow or overloaded, or a payment still processing) with a growing pause.
func (c *Client) call(ctx context.Context, fn func(ctx context.Context) error) error {
	var err error
	for attempt := range c.attempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(err, ctx.Err())
			case <-time.After(c.backoff << (attempt - 1)):
			}
		}
		actx, cancel := context.WithTimeout(ctx, c.timeout)
		err = fn(actx)
		cancel()
		if err == nil || !retryable(err) || ctx.Err() != nil {
			return err
		}
	}
	return err
}

func retryable(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted, connect.CodeAborted:
		return true
	}
	return false
}

// mapError names the answers booking may want to tell apart. Booking's saga treats every
// error as "payment unavailable" and tries again later, which is right for all of them.
func mapError(method string, err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeNotFound:
		return fmt.Errorf("%s: %w: %w", method, ErrNoPayment, err)
	case connect.CodeFailedPrecondition:
		return fmt.Errorf("%s: %w: %w", method, ErrRefused, err)
	}
	return fmt.Errorf("%s: %w", method, err)
}
