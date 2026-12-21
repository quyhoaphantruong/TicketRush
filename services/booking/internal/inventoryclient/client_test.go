package inventoryclient_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1/inventoryv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/inventoryclient"
)

// server is an in-process InventoryService with canned answers, so the adapter is tested
// over real gRPC without the inventory service.
type server struct {
	inventoryv1connect.UnimplementedInventoryServiceHandler
	mu        sync.Mutex
	calls     map[string]int
	failFirst int // first N calls of any method answer UNAVAILABLE
	hold      *inventoryv1.GetHoldResponse
	lastReq   any
}

func (s *server) enter(method string, req any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[method]++
	s.lastReq = req
	if s.failFirst > 0 {
		s.failFirst--
		return connect.NewError(connect.CodeUnavailable, errors.New("starting up"))
	}
	return nil
}

func (s *server) GetHold(_ context.Context, req *connect.Request[inventoryv1.GetHoldRequest]) (*connect.Response[inventoryv1.GetHoldResponse], error) {
	if err := s.enter("GetHold", req.Msg); err != nil {
		return nil, err
	}
	if req.Msg.GetHoldId() != s.hold.GetHoldId() {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("hold not found"))
	}
	return connect.NewResponse(s.hold), nil
}

func (s *server) ConfirmHold(_ context.Context, req *connect.Request[inventoryv1.ConfirmHoldRequest]) (*connect.Response[inventoryv1.ConfirmHoldResponse], error) {
	if err := s.enter("ConfirmHold", req.Msg); err != nil {
		return nil, err
	}
	res := inventoryv1.ConfirmHoldResult_CONFIRM_HOLD_RESULT_CONFIRMED
	if req.Msg.GetBookingId() == lostBooking.String() {
		res = inventoryv1.ConfirmHoldResult_CONFIRM_HOLD_RESULT_SEATS_LOST
	}
	return connect.NewResponse(&inventoryv1.ConfirmHoldResponse{Result: res}), nil
}

func (s *server) ReleaseHold(_ context.Context, req *connect.Request[inventoryv1.ReleaseHoldRequest]) (*connect.Response[inventoryv1.ReleaseHoldResponse], error) {
	if err := s.enter("ReleaseHold", req.Msg); err != nil {
		return nil, err
	}
	switch req.Msg.GetHoldId() {
	case confirmedHold.String():
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("hold already used"))
	case s.hold.GetHoldId():
		return connect.NewResponse(&inventoryv1.ReleaseHoldResponse{}), nil
	}
	return nil, connect.NewError(connect.CodeNotFound, errors.New("hold not found"))
}

var (
	lostBooking   = uuid.New()
	confirmedHold = uuid.New()
)

// start serves like inventory's main.go: HTTP/1.1 plus unencrypted HTTP/2 (h2c).
func start(t *testing.T) (*server, *inventoryclient.Client) {
	t.Helper()
	s := &server{calls: map[string]int{}, hold: &inventoryv1.GetHoldResponse{
		HoldId:     uuid.NewString(),
		UserId:     uuid.NewString(),
		EventId:    uuid.NewString(),
		Status:     inventoryv1.HoldStatus_HOLD_STATUS_ACTIVE,
		ExpiresAt:  timestamppb.New(time.Date(2026, 12, 20, 13, 10, 0, 0, time.UTC)),
		Currency:   "USD",
		TotalCents: 10500,
		Seats: []*inventoryv1.Seat{
			{SeatId: uuid.NewString(), PriceCents: 5000},
			{SeatId: uuid.NewString(), PriceCents: 5500},
		},
	}}
	mux := http.NewServeMux()
	mux.Handle(inventoryv1connect.NewInventoryServiceHandler(s))
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	return s, inventoryclient.New(srv.URL)
}

func TestGetHold(t *testing.T) {
	s, c := start(t)
	ctx := context.Background()
	h, err := c.GetHold(ctx, uuid.MustParse(s.hold.HoldId))
	if err != nil {
		t.Fatal(err)
	}
	if h.ID.String() != s.hold.HoldId || h.UserID.String() != s.hold.UserId || h.EventID.String() != s.hold.EventId {
		t.Fatalf("ids = %+v", h)
	}
	if h.Status != booking.HoldActive || h.Currency != "USD" || h.TotalCents != 10500 ||
		!h.ExpiresAt.Equal(time.Date(2026, 12, 20, 13, 10, 0, 0, time.UTC)) {
		t.Fatalf("hold = %+v", h)
	}
	if len(h.Seats) != 2 || h.Seats[1].SeatID.String() != s.hold.Seats[1].SeatId || h.Seats[1].PriceCents != 5500 {
		t.Fatalf("seats = %+v", h.Seats)
	}

	if _, err := c.GetHold(ctx, uuid.New()); !errors.Is(err, booking.ErrHoldNotFound) {
		t.Fatalf("missing hold: err = %v", err)
	}
}

func TestConfirmHold(t *testing.T) {
	_, c := start(t)
	ctx := context.Background()
	if r, err := c.ConfirmHold(ctx, uuid.New(), uuid.New()); err != nil || r != booking.Confirmed {
		t.Fatalf("ConfirmHold = %v, %v", r, err)
	}
	if r, err := c.ConfirmHold(ctx, uuid.New(), lostBooking); err != nil || r != booking.SeatsLost {
		t.Fatalf("ConfirmHold (lost) = %v, %v", r, err)
	}
}

func TestReleaseHold(t *testing.T) {
	s, c := start(t)
	ctx := context.Background()
	user := uuid.New()
	if err := c.ReleaseHold(ctx, uuid.MustParse(s.hold.HoldId), user); err != nil {
		t.Fatal(err)
	}
	if req := s.lastReq.(*inventoryv1.ReleaseHoldRequest); req.GetUserId() != user.String() {
		t.Fatalf("user_id sent = %q", req.GetUserId())
	}
	if err := c.ReleaseHold(ctx, confirmedHold, user); !errors.Is(err, booking.ErrHoldConfirmed) {
		t.Fatalf("confirmed hold: err = %v", err)
	}
	if err := c.ReleaseHold(ctx, uuid.New(), user); !errors.Is(err, booking.ErrHoldNotFound) {
		t.Fatalf("missing hold: err = %v", err)
	}
}

func TestRetriesUnavailable(t *testing.T) {
	s, c := start(t)
	s.failFirst = 2
	if _, err := c.GetHold(context.Background(), uuid.MustParse(s.hold.HoldId)); err != nil {
		t.Fatalf("want success on the 3rd attempt: %v", err)
	}
	if s.calls["GetHold"] != 3 {
		t.Fatalf("attempts = %d, want 3", s.calls["GetHold"])
	}

	s.failFirst = 5
	_, err := c.GetHold(context.Background(), uuid.MustParse(s.hold.HoldId))
	if connect.CodeOf(err) != connect.CodeUnavailable {
		t.Fatalf("err = %v, want UNAVAILABLE after the last attempt", err)
	}
}

func TestInventoryDown(t *testing.T) {
	c := inventoryclient.New("http://127.0.0.1:1") // nothing listens there
	_, err := c.GetHold(context.Background(), uuid.New())
	if err == nil || errors.Is(err, booking.ErrHoldNotFound) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
}
