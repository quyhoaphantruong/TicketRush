package paymentclient_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	paymentv1 "github.com/quyhoaphantruong/TicketRush/api/gen/payment/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/payment/v1/paymentv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/paymentclient"
)

// server is an in-process PaymentService with canned answers, so the adapter is tested over
// real gRPC without the payment service (or Stripe).
type server struct {
	paymentv1connect.UnimplementedPaymentServiceHandler
	mu        sync.Mutex
	calls     map[string]int
	failFirst int // first N calls of any method answer with failCode
	failCode  connect.Code
	paid      uuid.UUID // CancelPayment answers ALREADY_PAID for this booking
	refused   uuid.UUID // FAILED_PRECONDITION for this booking
	lastReq   any
}

func (s *server) enter(method string, req any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[method]++
	s.lastReq = req
	if s.failFirst > 0 {
		s.failFirst--
		return connect.NewError(s.failCode, errors.New("try again"))
	}
	return nil
}

func (s *server) check(bookingID string) error {
	if bookingID == s.refused.String() {
		return connect.NewError(connect.CodeFailedPrecondition, errors.New("payment was cancelled"))
	}
	return nil
}

func (s *server) CreatePayment(_ context.Context, req *connect.Request[paymentv1.CreatePaymentRequest]) (*connect.Response[paymentv1.CreatePaymentResponse], error) {
	if err := s.enter("CreatePayment", req.Msg); err != nil {
		return nil, err
	}
	if err := s.check(req.Msg.GetBookingId()); err != nil {
		return nil, err
	}
	return connect.NewResponse(&paymentv1.CreatePaymentResponse{ClientSecret: "pi_1_secret_" + req.Msg.GetBookingId()}), nil
}

func (s *server) CancelPayment(_ context.Context, req *connect.Request[paymentv1.CancelPaymentRequest]) (*connect.Response[paymentv1.CancelPaymentResponse], error) {
	if err := s.enter("CancelPayment", req.Msg); err != nil {
		return nil, err
	}
	res := paymentv1.CancelPaymentResult_CANCEL_PAYMENT_RESULT_CANCELLED
	if req.Msg.GetBookingId() == s.paid.String() {
		res = paymentv1.CancelPaymentResult_CANCEL_PAYMENT_RESULT_ALREADY_PAID
	}
	return connect.NewResponse(&paymentv1.CancelPaymentResponse{Result: res}), nil
}

func (s *server) RefundPayment(_ context.Context, req *connect.Request[paymentv1.RefundPaymentRequest]) (*connect.Response[paymentv1.RefundPaymentResponse], error) {
	if err := s.enter("RefundPayment", req.Msg); err != nil {
		return nil, err
	}
	if err := s.check(req.Msg.GetBookingId()); err != nil {
		return nil, err
	}
	if req.Msg.GetBookingId() == missing.String() {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no payment for this booking"))
	}
	return connect.NewResponse(&paymentv1.RefundPaymentResponse{}), nil
}

var missing = uuid.New()

// start serves like payment's main.go: HTTP/1.1 plus unencrypted HTTP/2 (h2c).
func start(t *testing.T) (*server, *paymentclient.Client) {
	t.Helper()
	s := &server{calls: map[string]int{}, paid: uuid.New(), refused: uuid.New(), failCode: connect.CodeUnavailable}
	mux := http.NewServeMux()
	mux.Handle(paymentv1connect.NewPaymentServiceHandler(s))
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	return s, paymentclient.New(srv.URL)
}

var ctx = context.Background()

func TestCreatePayment(t *testing.T) {
	s, c := start(t)
	b := uuid.New()
	secret, err := c.CreatePayment(ctx, b, 10500, "USD")
	if err != nil || secret != "pi_1_secret_"+b.String() {
		t.Fatalf("CreatePayment = %q, %v", secret, err)
	}
	req := s.lastReq.(*paymentv1.CreatePaymentRequest)
	if req.GetBookingId() != b.String() || req.GetAmountCents() != 10500 || req.GetCurrency() != "USD" {
		t.Fatalf("request = %v", req)
	}
	if _, err := c.CreatePayment(ctx, s.refused, 100, "USD"); !errors.Is(err, paymentclient.ErrRefused) {
		t.Fatalf("refused: err = %v", err)
	}
}

func TestCancelPayment(t *testing.T) {
	s, c := start(t)
	if r, err := c.CancelPayment(ctx, uuid.New()); err != nil || r != booking.PaymentCancelled {
		t.Fatalf("CancelPayment = %v, %v", r, err)
	}
	if r, err := c.CancelPayment(ctx, s.paid); err != nil || r != booking.PaymentAlreadyPaid {
		t.Fatalf("CancelPayment (paid) = %v, %v", r, err)
	}
}

func TestRefundPayment(t *testing.T) {
	s, c := start(t)
	if err := c.RefundPayment(ctx, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if err := c.RefundPayment(ctx, missing); !errors.Is(err, paymentclient.ErrNoPayment) {
		t.Fatalf("missing: err = %v", err)
	}
	if err := c.RefundPayment(ctx, s.refused); !errors.Is(err, paymentclient.ErrRefused) {
		t.Fatalf("not paid: err = %v", err)
	}
}

func TestRetries(t *testing.T) {
	for _, code := range []connect.Code{connect.CodeUnavailable, connect.CodeAborted} {
		s, c := start(t)
		s.failCode, s.failFirst = code, 2
		if _, err := c.CancelPayment(ctx, uuid.New()); err != nil {
			t.Fatalf("%v: want success on the 3rd attempt: %v", code, err)
		}
		if s.calls["CancelPayment"] != 3 {
			t.Fatalf("%v: attempts = %d, want 3", code, s.calls["CancelPayment"])
		}
	}

	s, c := start(t)
	s.failFirst = 5
	if err := c.RefundPayment(ctx, uuid.New()); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Fatalf("err = %v, want UNAVAILABLE after the last attempt", err)
	}

	// Not retried: a refusal won't change.
	s, c = start(t)
	if _, err := c.CreatePayment(ctx, s.refused, 100, "USD"); err == nil || s.calls["CreatePayment"] != 1 {
		t.Fatalf("err = %v, attempts = %d", err, s.calls["CreatePayment"])
	}
}

func TestPaymentDown(t *testing.T) {
	c := paymentclient.New("http://127.0.0.1:1") // nothing listens there
	_, err := c.CreatePayment(ctx, uuid.New(), 100, "USD")
	if err == nil || errors.Is(err, paymentclient.ErrRefused) || errors.Is(err, paymentclient.ErrNoPayment) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
}
