package userclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	userv1 "github.com/quyhoaphantruong/TicketRush/api/gen/user/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/user/v1/userv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/notify"
)

type fakeUsers struct {
	userv1connect.UnimplementedUserServiceHandler
	known     uuid.UUID
	failFirst int32 // UNAVAILABLE this many times
	calls     atomic.Int32
}

func (f *fakeUsers) GetUser(_ context.Context, req *connect.Request[userv1.GetUserRequest]) (*connect.Response[userv1.GetUserResponse], error) {
	if f.calls.Add(1) <= f.failFirst {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("starting up"))
	}
	if req.Msg.GetUserId() != f.known.String() {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("user not found"))
	}
	return connect.NewResponse(&userv1.GetUserResponse{UserId: f.known.String(), Username: "hoa", Email: "hoa@example.com"}), nil
}

// newClient serves f over real h2c gRPC, like in compose.
func newClient(t *testing.T, f *fakeUsers) *Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(userv1connect.NewUserServiceHandler(f))
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	c := New(srv.URL)
	c.backoff = time.Millisecond
	return c
}

func TestLookup(t *testing.T) {
	f := &fakeUsers{known: uuid.New()}
	c := newClient(t, f)
	r, err := c.Lookup(context.Background(), f.known)
	if err != nil || r.Email != "hoa@example.com" || r.Username != "hoa" {
		t.Fatalf("Lookup = %+v, %v", r, err)
	}
}

func TestLookupUnknownIsNotRetried(t *testing.T) {
	f := &fakeUsers{known: uuid.New()}
	c := newClient(t, f)
	_, err := c.Lookup(context.Background(), uuid.New())
	if !errors.Is(err, notify.ErrUnknownUser) {
		t.Fatalf("err = %v, want ErrUnknownUser", err)
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}
}

func TestLookupRetriesUnavailable(t *testing.T) {
	f := &fakeUsers{known: uuid.New(), failFirst: 2}
	c := newClient(t, f)
	if _, err := c.Lookup(context.Background(), f.known); err != nil {
		t.Fatalf("after 2 failures: %v", err)
	}

	f = &fakeUsers{known: uuid.New(), failFirst: 99}
	c = newClient(t, f)
	_, err := c.Lookup(context.Background(), f.known)
	if err == nil || errors.Is(err, notify.ErrUnknownUser) || connect.CodeOf(err) != connect.CodeUnavailable {
		t.Fatalf("user service down: %v, want a retryable UNAVAILABLE", err)
	}
	if n := f.calls.Load(); n != DefaultAttempts {
		t.Fatalf("calls = %d, want %d", n, DefaultAttempts)
	}
}
