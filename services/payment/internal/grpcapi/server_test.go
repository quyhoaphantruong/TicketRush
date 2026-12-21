package grpcapi_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	paymentv1 "github.com/quyhoaphantruong/TicketRush/api/gen/payment/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/payment/v1/paymentv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/grpcapi"
	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
)

type fakePayments struct {
	err       error
	cancelRes payment.CancelResult
	gotAmount int64
	gotCur    string
}

func (f *fakePayments) Create(_ context.Context, _ uuid.UUID, amount int64, currency string) (string, error) {
	f.gotAmount, f.gotCur = amount, currency
	return "pi_1_secret_x", f.err
}

func (f *fakePayments) Cancel(context.Context, uuid.UUID) (payment.CancelResult, error) {
	return f.cancelRes, f.err
}

func (f *fakePayments) Refund(context.Context, uuid.UUID) error { return f.err }

func start(t *testing.T) (*fakePayments, paymentv1connect.PaymentServiceClient) {
	t.Helper()
	f := &fakePayments{cancelRes: payment.Cancelled}
	srv := httptest.NewUnstartedServer(grpcapi.NewHandler(f, slog.New(slog.NewTextHandler(io.Discard, nil))))
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return f, paymentv1connect.NewPaymentServiceClient(&http.Client{Transport: &http.Transport{Protocols: p}}, srv.URL, connect.WithGRPC())
}

func TestCalls(t *testing.T) {
	f, c := start(t)
	ctx := context.Background()
	b := uuid.NewString()
	res, err := c.CreatePayment(ctx, connect.NewRequest(&paymentv1.CreatePaymentRequest{BookingId: b, AmountCents: 4200, Currency: "USD"}))
	if err != nil || res.Msg.GetClientSecret() != "pi_1_secret_x" || f.gotAmount != 4200 || f.gotCur != "USD" {
		t.Fatalf("CreatePayment = %v, %v (%d %s)", res, err, f.gotAmount, f.gotCur)
	}
	cr, err := c.CancelPayment(ctx, connect.NewRequest(&paymentv1.CancelPaymentRequest{BookingId: b}))
	if err != nil || cr.Msg.GetResult() != paymentv1.CancelPaymentResult_CANCEL_PAYMENT_RESULT_CANCELLED {
		t.Fatalf("CancelPayment = %v, %v", cr, err)
	}
	f.cancelRes = payment.AlreadyPaid
	cr, err = c.CancelPayment(ctx, connect.NewRequest(&paymentv1.CancelPaymentRequest{BookingId: b}))
	if err != nil || cr.Msg.GetResult() != paymentv1.CancelPaymentResult_CANCEL_PAYMENT_RESULT_ALREADY_PAID {
		t.Fatalf("CancelPayment = %v, %v", cr, err)
	}
	if _, err := c.RefundPayment(ctx, connect.NewRequest(&paymentv1.RefundPaymentRequest{BookingId: b})); err != nil {
		t.Fatal(err)
	}
	_, err = c.RefundPayment(ctx, connect.NewRequest(&paymentv1.RefundPaymentRequest{BookingId: "nope"}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("bad id: %v", err)
	}
}

func TestErrorCodes(t *testing.T) {
	f, c := start(t)
	for _, tc := range []struct {
		err  error
		want connect.Code
	}{
		{payment.ErrInvalidInput, connect.CodeInvalidArgument},
		{payment.ErrPaymentNotFound, connect.CodeNotFound},
		{payment.ErrPaymentCancelled, connect.CodeFailedPrecondition},
		{payment.ErrAmountMismatch, connect.CodeFailedPrecondition},
		{payment.ErrNotPaid, connect.CodeFailedPrecondition},
		{payment.ErrProcessing, connect.CodeAborted},
		{fmt.Errorf("x: %w", payment.ErrProviderRejected), connect.CodeFailedPrecondition},
		{fmt.Errorf("x: %w", payment.ErrProviderUnavailable), connect.CodeUnavailable},
		{errors.New("pq: secret table detail"), connect.CodeInternal},
	} {
		f.err = tc.err
		_, err := c.RefundPayment(context.Background(), connect.NewRequest(&paymentv1.RefundPaymentRequest{BookingId: uuid.NewString()}))
		if connect.CodeOf(err) != tc.want {
			t.Errorf("%v: code = %v, want %v", tc.err, connect.CodeOf(err), tc.want)
		}
		if tc.want == connect.CodeInternal {
			var ce *connect.Error
			if errors.As(err, &ce) && ce.Message() != "internal error" {
				t.Errorf("internal error leaked: %q", ce.Message())
			}
		}
	}
}
