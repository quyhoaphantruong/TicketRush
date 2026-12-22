// Package userclient implements notify.Directory with the user service's internal API
// (api/proto/user/v1), speaking real gRPC over unencrypted HTTP/2 (h2c), like booking's
// paymentclient.
package userclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	userv1 "github.com/quyhoaphantruong/TicketRush/api/gen/user/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/user/v1/userv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/notify"
)

// Defaults. A lookup is one indexed read, so it should be quick.
const (
	DefaultTimeout  = 2 * time.Second
	DefaultAttempts = 3
)

// Client looks users up.
type Client struct {
	rpc      userv1connect.UserServiceClient
	timeout  time.Duration
	attempts int
	backoff  time.Duration
}

var _ notify.Directory = (*Client)(nil)

// New returns a client for baseURL, e.g. "http://user:9090".
func New(baseURL string) *Client {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true) // gRPC needs HTTP/2; inside the cluster it is not TLS (yet)
	return newWith(&http.Client{Transport: &http.Transport{Protocols: p}}, baseURL, connect.WithGRPC())
}

func newWith(hc connect.HTTPClient, baseURL string, opts ...connect.ClientOption) *Client {
	return &Client{
		rpc:      userv1connect.NewUserServiceClient(hc, baseURL, opts...),
		timeout:  DefaultTimeout,
		attempts: DefaultAttempts,
		backoff:  100 * time.Millisecond,
	}
}

// Lookup returns the user's address and name. NOT_FOUND becomes notify.ErrUnknownUser;
// anything else is an error the consumer will retry.
func (c *Client) Lookup(ctx context.Context, userID uuid.UUID) (notify.Recipient, error) {
	var res *connect.Response[userv1.GetUserResponse]
	var err error
	for attempt := range c.attempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return notify.Recipient{}, errors.Join(err, ctx.Err())
			case <-time.After(c.backoff << (attempt - 1)):
			}
		}
		actx, cancel := context.WithTimeout(ctx, c.timeout)
		res, err = c.rpc.GetUser(actx, connect.NewRequest(&userv1.GetUserRequest{UserId: userID.String()}))
		cancel()
		if err == nil || !retryable(err) || ctx.Err() != nil {
			break
		}
	}
	switch {
	case connect.CodeOf(err) == connect.CodeNotFound:
		return notify.Recipient{}, fmt.Errorf("GetUser %s: %w", userID, notify.ErrUnknownUser)
	case err != nil:
		return notify.Recipient{}, fmt.Errorf("GetUser %s: %w", userID, err)
	case res.Msg.GetEmail() == "":
		return notify.Recipient{}, fmt.Errorf("GetUser %s: empty email", userID)
	}
	return notify.Recipient{Email: res.Msg.GetEmail(), Username: res.Msg.GetUsername()}, nil
}

func retryable(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted, connect.CodeAborted:
		return true
	}
	return false
}
