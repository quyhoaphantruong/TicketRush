// Package stripeclient implements payment.Stripe with stripe-go: PaymentIntents (created
// with the booking ID as idempotency key), cancelling them, and refunds.
//
// Only this package imports the Stripe API client, so the rest of the service, and every
// test outside this package, runs against fakes.
package stripeclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/stripe/stripe-go/v87"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
)

// Client talks to Stripe with one secret key.
type Client struct {
	sc *stripe.Client
}

var _ payment.Stripe = (*Client)(nil)

// New returns a client for the secret key (sk_test_... in this project).
func New(secretKey string, opts ...stripe.ClientOption) *Client {
	return &Client{sc: stripe.NewClient(secretKey, opts...)}
}

// WithBaseURL points the client at another API server. For tests.
func WithBaseURL(url string) stripe.ClientOption {
	return stripe.WithBackends(stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		URL:               stripe.String(url),
		MaxNetworkRetries: stripe.Int64(0),
	}))
}

func (c *Client) CreatePaymentIntent(ctx context.Context, in payment.CreateIntentInput) (payment.Intent, error) {
	params := &stripe.PaymentIntentCreateParams{
		Amount:   stripe.Int64(in.AmountCents),
		Currency: stripe.String(strings.ToLower(in.Currency)),
		// Lets Stripe's Payment Element offer every method enabled in the dashboard.
		AutomaticPaymentMethods: &stripe.PaymentIntentCreateAutomaticPaymentMethodsParams{Enabled: stripe.Bool(true)},
		// The webhook uses these to find the payment if the PaymentIntent ID isn't recorded yet.
		Metadata: map[string]string{
			"booking_id": in.BookingID.String(),
			"payment_id": in.PaymentID.String(),
		},
	}
	params.SetIdempotencyKey(in.IdempotencyKey)
	pi, err := c.sc.V1PaymentIntents.Create(ctx, params)
	if err != nil {
		return payment.Intent{}, classify(err)
	}
	return toIntent(pi), nil
}

func (c *Client) CancelPaymentIntent(ctx context.Context, id string) (payment.Intent, error) {
	pi, err := c.sc.V1PaymentIntents.Cancel(ctx, id, &stripe.PaymentIntentCancelParams{})
	if err == nil {
		return toIntent(pi), nil
	}
	// Already succeeded, processing or cancelled: Stripe refuses, so report its state.
	var se *stripe.Error
	if errors.As(err, &se) && se.Code == stripe.ErrorCodePaymentIntentUnexpectedState {
		pi, err = c.sc.V1PaymentIntents.Retrieve(ctx, id, &stripe.PaymentIntentRetrieveParams{})
		if err == nil {
			return toIntent(pi), nil
		}
	}
	return payment.Intent{}, classify(err)
}

func (c *Client) CreateRefund(ctx context.Context, in payment.CreateRefundInput) (payment.StripeRefund, error) {
	params := &stripe.RefundCreateParams{
		PaymentIntent: stripe.String(in.PaymentIntentID),
		Amount:        stripe.Int64(in.AmountCents),
		Metadata:      map[string]string{"booking_id": in.BookingID.String()},
	}
	params.SetIdempotencyKey(in.IdempotencyKey)
	r, err := c.sc.V1Refunds.Create(ctx, params)
	if err != nil {
		return payment.StripeRefund{}, classify(err)
	}
	return payment.StripeRefund{ID: r.ID, Status: string(r.Status)}, nil
}

func toIntent(pi *stripe.PaymentIntent) payment.Intent {
	return payment.Intent{ID: pi.ID, ClientSecret: pi.ClientSecret, Status: string(pi.Status)}
}

// classify wraps err in payment.ErrProviderRejected (Stripe said no: retrying the same
// request won't help) or payment.ErrProviderUnavailable (may pass: network, timeout, 5xx,
// rate limit, or an idempotent request still in progress).
func classify(err error) error {
	var se *stripe.Error
	if errors.As(err, &se) {
		switch s := se.HTTPStatusCode; {
		case s == http.StatusTooManyRequests, s == http.StatusConflict, s >= 500:
		case s >= 400:
			return fmt.Errorf("%w: %w", payment.ErrProviderRejected, err)
		}
	}
	return fmt.Errorf("%w: %w", payment.ErrProviderUnavailable, err)
}
