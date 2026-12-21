// Package inventoryclient implements booking.Inventory with the generated connect client
// for inventory's internal API (api/proto/inventory/v1), speaking real gRPC over
// unencrypted HTTP/2 (h2c), as in api/README.md.
package inventoryclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	inventoryv1 "github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1/inventoryv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
)

// Defaults (ADR: short timeout, retried with backoff).
const (
	DefaultTimeout  = 2 * time.Second
	DefaultAttempts = 3
)

// Client calls inventory. Every call is idempotent, so a failed attempt is simply repeated.
type Client struct {
	rpc      inventoryv1connect.InventoryServiceClient
	timeout  time.Duration
	attempts int
	backoff  time.Duration
}

var _ booking.Inventory = (*Client)(nil)

// New returns a client for baseURL, e.g. "http://inventory:9090".
func New(baseURL string) *Client {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true) // gRPC needs HTTP/2; inside the cluster it is not TLS (yet)
	httpClient := &http.Client{Transport: &http.Transport{Protocols: p}}
	return &Client{
		rpc:      inventoryv1connect.NewInventoryServiceClient(httpClient, baseURL, connect.WithGRPC()),
		timeout:  DefaultTimeout,
		attempts: DefaultAttempts,
		backoff:  100 * time.Millisecond,
	}
}

func (c *Client) GetHold(ctx context.Context, holdID uuid.UUID) (booking.Hold, error) {
	var res *connect.Response[inventoryv1.GetHoldResponse]
	err := c.call(ctx, func(ctx context.Context) (err error) {
		res, err = c.rpc.GetHold(ctx, connect.NewRequest(&inventoryv1.GetHoldRequest{HoldId: holdID.String()}))
		return err
	})
	if err != nil {
		return booking.Hold{}, mapError(err)
	}
	return toHold(res.Msg)
}

func (c *Client) ConfirmHold(ctx context.Context, holdID, bookingID uuid.UUID) (booking.ConfirmResult, error) {
	var res *connect.Response[inventoryv1.ConfirmHoldResponse]
	err := c.call(ctx, func(ctx context.Context) (err error) {
		res, err = c.rpc.ConfirmHold(ctx, connect.NewRequest(&inventoryv1.ConfirmHoldRequest{
			HoldId: holdID.String(), BookingId: bookingID.String(),
		}))
		return err
	})
	if err != nil {
		return 0, mapError(err)
	}
	switch res.Msg.GetResult() {
	case inventoryv1.ConfirmHoldResult_CONFIRM_HOLD_RESULT_CONFIRMED:
		return booking.Confirmed, nil
	case inventoryv1.ConfirmHoldResult_CONFIRM_HOLD_RESULT_SEATS_LOST:
		return booking.SeatsLost, nil
	}
	return 0, fmt.Errorf("ConfirmHold: unknown result %v", res.Msg.GetResult())
}

func (c *Client) ReleaseHold(ctx context.Context, holdID, userID uuid.UUID) error {
	err := c.call(ctx, func(ctx context.Context) error {
		_, err := c.rpc.ReleaseHold(ctx, connect.NewRequest(&inventoryv1.ReleaseHoldRequest{
			HoldId: holdID.String(), UserId: userID.String(),
		}))
		return err
	})
	return mapError(err)
}

// call runs fn with a per-attempt timeout, retrying only errors that may pass
// (inventory down, slow or overloaded) with a growing pause.
func (c *Client) call(ctx context.Context, fn func(ctx context.Context) error) error {
	var err error
	for attempt := range c.attempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(err, ctx.Err())
			case <-time.After(c.backoff << (attempt - 1)):
			}
		}
		actx, cancel := context.WithTimeout(ctx, c.timeout)
		err = fn(actx)
		cancel()
		if err == nil || !retryable(err) || ctx.Err() != nil {
			return err
		}
	}
	return err
}

func retryable(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted, connect.CodeAborted:
		return true
	}
	return false
}

// mapError turns the API's answers into booking's errors. Anything else is returned as is,
// and booking treats it as "inventory unavailable".
func mapError(err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeNotFound:
		return fmt.Errorf("%w: %w", booking.ErrHoldNotFound, err)
	case connect.CodeFailedPrecondition:
		return fmt.Errorf("%w: %w", booking.ErrHoldConfirmed, err)
	}
	return err
}

func toHold(m *inventoryv1.GetHoldResponse) (booking.Hold, error) {
	h := booking.Hold{
		Currency:   m.GetCurrency(),
		TotalCents: m.GetTotalCents(),
		ExpiresAt:  m.GetExpiresAt().AsTime(),
	}
	var err error
	if h.ID, err = uuid.Parse(m.GetHoldId()); err != nil {
		return h, fmt.Errorf("GetHold: bad hold_id: %w", err)
	}
	if h.UserID, err = uuid.Parse(m.GetUserId()); err != nil {
		return h, fmt.Errorf("GetHold: bad user_id: %w", err)
	}
	if h.EventID, err = uuid.Parse(m.GetEventId()); err != nil {
		return h, fmt.Errorf("GetHold: bad event_id: %w", err)
	}
	switch m.GetStatus() {
	case inventoryv1.HoldStatus_HOLD_STATUS_ACTIVE:
		h.Status = booking.HoldActive
	case inventoryv1.HoldStatus_HOLD_STATUS_CONFIRMED:
		h.Status = booking.HoldConfirmed
	case inventoryv1.HoldStatus_HOLD_STATUS_RELEASED:
		h.Status = booking.HoldReleased
	case inventoryv1.HoldStatus_HOLD_STATUS_EXPIRED:
		h.Status = booking.HoldExpired
	default:
		return h, fmt.Errorf("GetHold: unknown status %v", m.GetStatus())
	}
	for _, st := range m.GetSeats() {
		id, err := uuid.Parse(st.GetSeatId())
		if err != nil {
			return h, fmt.Errorf("GetHold: bad seat_id: %w", err)
		}
		h.Seats = append(h.Seats, booking.Item{SeatID: id, PriceCents: st.GetPriceCents()})
	}
	return h, nil
}
