// Package grpcapi is the inventory service's internal API for the booking service:
// InventoryService from api/proto/inventory/v1, served with connect-go. Connect answers
// gRPC, gRPC-Web and Connect clients on the same handler.
//
// It is mounted on the internal port only, never on the public router: these calls
// trust the user_id and booking_id they are given.
package grpcapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1/inventoryv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
)

// Holds is what the internal API needs. *hold.Service implements it.
type Holds interface {
	Get(ctx context.Context, holdID uuid.UUID) (hold.Details, error)
	Confirm(ctx context.Context, holdID, bookingID uuid.UUID) error
	Release(ctx context.Context, userID, holdID uuid.UUID) error
}

// NewHandler returns an http.Handler serving InventoryService under /inventory.v1.InventoryService/.
func NewHandler(holds Holds, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	path, h := inventoryv1connect.NewInventoryServiceHandler(&server{holds: holds, log: log})
	mux.Handle(path, h)
	return mux
}

type server struct {
	holds Holds
	log   *slog.Logger
}

var _ inventoryv1connect.InventoryServiceHandler = (*server)(nil)

func (s *server) GetHold(ctx context.Context, req *connect.Request[inventoryv1.GetHoldRequest]) (*connect.Response[inventoryv1.GetHoldResponse], error) {
	holdID, err := parseID("hold_id", req.Msg.GetHoldId())
	if err != nil {
		return nil, err
	}
	d, err := s.holds.Get(ctx, holdID)
	if err != nil {
		return nil, s.toConnectError(ctx, "GetHold", err)
	}

	seats := make([]*inventoryv1.Seat, len(d.Seats))
	for i, st := range d.Seats {
		seats[i] = &inventoryv1.Seat{SeatId: st.SeatID.String(), PriceCents: st.PriceCents}
	}
	return connect.NewResponse(&inventoryv1.GetHoldResponse{
		HoldId:     d.ID.String(),
		UserId:     d.UserID.String(),
		EventId:    d.EventID.String(),
		Status:     toProtoStatus(d.Status),
		ExpiresAt:  timestamppb.New(d.ExpiresAt),
		Currency:   d.Currency,
		TotalCents: d.TotalCents,
		Seats:      seats,
	}), nil
}

func (s *server) ConfirmHold(ctx context.Context, req *connect.Request[inventoryv1.ConfirmHoldRequest]) (*connect.Response[inventoryv1.ConfirmHoldResponse], error) {
	holdID, err := parseID("hold_id", req.Msg.GetHoldId())
	if err != nil {
		return nil, err
	}
	bookingID, err := parseID("booking_id", req.Msg.GetBookingId())
	if err != nil {
		return nil, err
	}

	result := inventoryv1.ConfirmHoldResult_CONFIRM_HOLD_RESULT_CONFIRMED
	err = s.holds.Confirm(ctx, holdID, bookingID)
	switch {
	case errors.Is(err, hold.ErrSeatsLost):
		// An answer booking acts on (refund), not a failure of the call.
		result = inventoryv1.ConfirmHoldResult_CONFIRM_HOLD_RESULT_SEATS_LOST
	case err != nil:
		return nil, s.toConnectError(ctx, "ConfirmHold", err)
	}
	return connect.NewResponse(&inventoryv1.ConfirmHoldResponse{Result: result}), nil
}

func (s *server) ReleaseHold(ctx context.Context, req *connect.Request[inventoryv1.ReleaseHoldRequest]) (*connect.Response[inventoryv1.ReleaseHoldResponse], error) {
	holdID, err := parseID("hold_id", req.Msg.GetHoldId())
	if err != nil {
		return nil, err
	}
	userID, err := parseID("user_id", req.Msg.GetUserId())
	if err != nil {
		return nil, err
	}
	if err := s.holds.Release(ctx, userID, holdID); err != nil {
		return nil, s.toConnectError(ctx, "ReleaseHold", err)
	}
	return connect.NewResponse(&inventoryv1.ReleaseHoldResponse{}), nil
}

func parseID(field, s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, errors.New(field+" must be a UUID"))
	}
	return id, nil
}

// toConnectError maps domain errors to gRPC codes. Anything unexpected is logged here
// and sent as a plain Internal, so database details don't leak to the caller.
func (s *server) toConnectError(ctx context.Context, method string, err error) error {
	switch {
	case errors.Is(err, hold.ErrHoldNotFound):
		return connect.NewError(connect.CodeNotFound, hold.ErrHoldNotFound)
	case errors.Is(err, hold.ErrHoldAlreadyUsed):
		return connect.NewError(connect.CodeFailedPrecondition, hold.ErrHoldAlreadyUsed)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// The caller gave up or its deadline passed; connect turns these into the right code.
		return err
	}
	s.log.ErrorContext(ctx, "internal call failed", "method", method, "err", err)
	return connect.NewError(connect.CodeInternal, errors.New("internal error"))
}

func toProtoStatus(s string) inventoryv1.HoldStatus {
	switch s {
	case hold.StatusActive:
		return inventoryv1.HoldStatus_HOLD_STATUS_ACTIVE
	case hold.StatusConfirmed:
		return inventoryv1.HoldStatus_HOLD_STATUS_CONFIRMED
	case hold.StatusReleased:
		return inventoryv1.HoldStatus_HOLD_STATUS_RELEASED
	case hold.StatusExpired:
		return inventoryv1.HoldStatus_HOLD_STATUS_EXPIRED
	}
	return inventoryv1.HoldStatus_HOLD_STATUS_UNSPECIFIED
}
