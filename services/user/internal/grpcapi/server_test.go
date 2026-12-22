package grpcapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	userv1 "github.com/quyhoaphantruong/TicketRush/api/gen/user/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/user/v1/userv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/user/internal/account"
)

type fakeUsers map[uuid.UUID]account.User

func (f fakeUsers) Get(_ context.Context, id uuid.UUID) (account.User, error) {
	if id == uuid.Max {
		return account.User{}, errors.New("db password=secret is down")
	}
	u, ok := f[id]
	if !ok {
		return account.User{}, account.ErrNotFound
	}
	return u, nil
}

func TestGetUser(t *testing.T) {
	id := uuid.New()
	srv := httptest.NewServer(NewHandler(fakeUsers{id: {ID: id, Username: "hoa", Email: "h@x.io"}}, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer srv.Close()
	c := userv1connect.NewUserServiceClient(srv.Client(), srv.URL)
	ctx := context.Background()

	res, err := c.GetUser(ctx, connect.NewRequest(&userv1.GetUserRequest{UserId: id.String()}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.GetEmail() != "h@x.io" || res.Msg.GetUsername() != "hoa" || res.Msg.GetUserId() != id.String() {
		t.Fatalf("GetUser = %v", res.Msg)
	}

	for label, c2 := range map[string]struct {
		id   string
		code connect.Code
	}{
		"unknown":   {uuid.NewString(), connect.CodeNotFound},
		"malformed": {"nope", connect.CodeInvalidArgument},
		"db error":  {uuid.Max.String(), connect.CodeInternal},
	} {
		_, err := c.GetUser(ctx, connect.NewRequest(&userv1.GetUserRequest{UserId: c2.id}))
		if connect.CodeOf(err) != c2.code {
			t.Errorf("%s: code %v, want %v (%v)", label, connect.CodeOf(err), c2.code, err)
		}
		if label == "db error" && err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("internal error leaked: %v", err)
		}
	}
}

