// Package grpcapi is the payment service's internal API for the booking service:
// PaymentService from api/proto/payment/v1, served with connect-go (gRPC, gRPC-Web and
// Connect on the same handler).
//
// It is mounted on the internal port only, never on the public router.
package grpcapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	paymentv1 "github.com/quyhoaphantruong/TicketRush/api/gen/payment/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/payment/v1/paymentv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
)

// Payments is what the internal API needs. *payment.Service implements it.
type Payments interface {
	Create(ctx context.Context, bookingID uuid.UUID, amountCents int64, currency string) (string, error)
	Cancel(ctx context.Context, bookingID uuid.UUID) (payment.CancelResult, error)
	Refund(ctx context.Context, bookingID uuid.UUID) error
}

// NewHandler returns an http.Handler serving PaymentService under /payment.v1.PaymentService/.
func NewHandler(payments Payments, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(paymentv1connect.NewPaymentServiceHandler(&server{payments: payments, log: log}))
	return mux
}

type server struct {
	payments Payments
	log      *slog.Logger
}

var _ paymentv1connect.PaymentServiceHandler = (*server)(nil)

func (s *server) CreatePayment(ctx context.Context, req *connect.Request[paymentv1.CreatePaymentRequest]) (*connect.Response[paymentv1.CreatePaymentResponse], error) {
	bookingID, err := parseID(req.Msg.GetBookingId())
	if err != nil {
		return nil, err
	}
	secret, err := s.payments.Create(ctx, bookingID, req.Msg.GetAmountCents(), req.Msg.GetCurrency())
	if err != nil {
		return nil, s.toConnectError(ctx, "CreatePayment", err)
	}
	return connect.NewResponse(&paymentv1.CreatePaymentResponse{ClientSecret: secret}), nil
}

func (s *server) CancelPayment(ctx context.Context, req *connect.Request[paymentv1.CancelPaymentRequest]) (*connect.Response[paymentv1.CancelPaymentResponse], error) {
	bookingID, err := parseID(req.Msg.GetBookingId())
	if err != nil {
		return nil, err
	}
	res, err := s.payments.Cancel(ctx, bookingID)
	if err != nil {
		return nil, s.toConnectError(ctx, "CancelPayment", err)
	}
	out := paymentv1.CancelPaymentResult_CANCEL_PAYMENT_RESULT_CANCELLED
	if res == payment.AlreadyPaid {
		out = paymentv1.CancelPaymentResult_CANCEL_PAYMENT_RESULT_ALREADY_PAID
	}
	return connect.NewResponse(&paymentv1.CancelPaymentResponse{Result: out}), nil
}

func (s *server) RefundPayment(ctx context.Context, req *connect.Request[paymentv1.RefundPaymentRequest]) (*connect.Response[paymentv1.RefundPaymentResponse], error) {
	bookingID, err := parseID(req.Msg.GetBookingId())
	if err != nil {
		return nil, err
	}
	if err := s.payments.Refund(ctx, bookingID); err != nil {
		return nil, s.toConnectError(ctx, "RefundPayment", err)
	}
	return connect.NewResponse(&paymentv1.RefundPaymentResponse{}), nil
}

func parseID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, errors.New("booking_id must be a UUID"))
	}
	return id, nil
}

// toConnectError maps domain errors to gRPC codes. Unexpected errors are logged here and
// sent as a plain Internal, so database details don't leak to the caller.
func (s *server) toConnectError(ctx context.Context, method string, err error) error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err // connect turns these into the right code
	case errors.Is(err, payment.ErrInvalidInput):
		return connect.NewError(connect.CodeInvalidArgument, payment.ErrInvalidInput)
	case errors.Is(err, payment.ErrPaymentNotFound):
		return connect.NewError(connect.CodeNotFound, payment.ErrPaymentNotFound)
	case errors.Is(err, payment.ErrPaymentCancelled),
		errors.Is(err, payment.ErrAmountMismatch),
		errors.Is(err, payment.ErrNotPaid):
		return connect.NewError(connect.CodeFailedPrecondition, unwrapDomain(err))
	case errors.Is(err, payment.ErrProcessing):
		return connect.NewError(connect.CodeAborted, payment.ErrProcessing)
	case errors.Is(err, payment.ErrProviderRejected):
		s.log.WarnContext(ctx, "stripe rejected the request", "method", method, "err", err)
		return connect.NewError(connect.CodeFailedPrecondition, payment.ErrProviderRejected)
	case errors.Is(err, payment.ErrProviderUnavailable):
		s.log.WarnContext(ctx, "stripe unavailable", "method", method, "err", err)
		return connect.NewError(connect.CodeUnavailable, payment.ErrProviderUnavailable)
	}
	s.log.ErrorContext(ctx, "internal call failed", "method", method, "err", err)
	return connect.NewError(connect.CodeInternal, errors.New("internal error"))
}

func unwrapDomain(err error) error {
	for _, e := range []error{payment.ErrPaymentCancelled, payment.ErrAmountMismatch, payment.ErrNotPaid} {
		if errors.Is(err, e) {
			return e
		}
	}
	return err
}
