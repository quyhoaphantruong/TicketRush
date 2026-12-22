// Package grpcapi is the user service's internal API: UserService from api/proto/user/v1,
// served with connect-go (gRPC, gRPC-Web and Connect on the same handler).
//
// It is mounted on the internal port only, never on the public router, so the gateway
// can't route a client to it.
package grpcapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	userv1 "github.com/quyhoaphantruong/TicketRush/api/gen/user/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/user/v1/userv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/user/internal/account"
)

// Users is what the internal API needs. *account.Service implements it.
type Users interface {
	Get(ctx context.Context, id uuid.UUID) (account.User, error)
}

// NewHandler returns an http.Handler serving UserService under /user.v1.UserService/.
func NewHandler(users Users, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(userv1connect.NewUserServiceHandler(&server{users: users, log: log}))
	return mux
}

type server struct {
	users Users
	log   *slog.Logger
}

var _ userv1connect.UserServiceHandler = (*server)(nil)

func (s *server) GetUser(ctx context.Context, req *connect.Request[userv1.GetUserRequest]) (*connect.Response[userv1.GetUserResponse], error) {
	id, err := uuid.Parse(req.Msg.GetUserId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("user_id must be a UUID"))
	}
	u, err := s.users.Get(ctx, id)
	switch {
	case errors.Is(err, account.ErrNotFound):
		return nil, connect.NewError(connect.CodeNotFound, account.ErrNotFound)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return nil, err // connect turns these into the right code
	case err != nil:
		s.log.ErrorContext(ctx, "internal call failed", "method", "GetUser", "err", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("internal error"))
	}
	return connect.NewResponse(&userv1.GetUserResponse{UserId: u.ID.String(), Username: u.Username, Email: u.Email}), nil
}
