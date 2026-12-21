package grpcapi_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	inventoryv1 "github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1"
	"github.com/quyhoaphantruong/TicketRush/api/gen/inventory/v1/inventoryv1connect"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/grpcapi"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// ---------- helpers ----------

// newServer serves the internal API like main.go does: HTTP/1.1 plus unencrypted HTTP/2.
func newServer(t *testing.T, pool *pgxpool.Pool) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(grpcapi.NewHandler(hold.NewService(pool), slog.New(slog.DiscardHandler)))
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// grpcClient talks real gRPC over h2c, as a gRPC client in another pod would.
func grpcClient(t *testing.T, pool *pgxpool.Pool) inventoryv1connect.InventoryServiceClient {
	t.Helper()
	srv := newServer(t, pool)
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	httpClient := &http.Client{Transport: &http.Transport{Protocols: p}}
	return inventoryv1connect.NewInventoryServiceClient(httpClient, srv.URL, connect.WithGRPC())
}

func newHold(t *testing.T, pool *pgxpool.Pool, user, eventID uuid.UUID, seats ...uuid.UUID) hold.Hold {
	t.Helper()
	h, err := hold.NewService(pool).Create(context.Background(), hold.CreateInput{
		UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("create hold: %v", err)
	}
	return h
}

func wantCode(t *testing.T, err error, want connect.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, want %v", want)
	}
	if got := connect.CodeOf(err); got != want {
		t.Fatalf("code = %v (%v), want %v", got, err, want)
	}
}

func seatStatus(t *testing.T, pool *pgxpool.Pool, eventID, seatID uuid.UUID) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(),
		`SELECT status FROM tickets WHERE event_id = $1 AND seat_id = $2`, eventID, seatID).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// ---------- GetHold ----------

func TestGetHold(t *testing.T) {
	pool := testdb.Pool(t)
	c := grpcClient(t, pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	user := uuid.New()
	h := newHold(t, pool, user, eventID, seats...)

	res, err := c.GetHold(context.Background(), connect.NewRequest(&inventoryv1.GetHoldRequest{HoldId: h.ID.String()}))
	if err != nil {
		t.Fatal(err)
	}
	got := res.Msg
	if got.GetHoldId() != h.ID.String() || got.GetUserId() != user.String() || got.GetEventId() != eventID.String() {
		t.Errorf("ids = %s %s %s", got.GetHoldId(), got.GetUserId(), got.GetEventId())
	}
	if got.GetStatus() != inventoryv1.HoldStatus_HOLD_STATUS_ACTIVE {
		t.Errorf("status = %v, want ACTIVE", got.GetStatus())
	}
	if !got.GetExpiresAt().AsTime().Equal(h.ExpiresAt) {
		t.Errorf("expires_at = %v, want %v", got.GetExpiresAt().AsTime(), h.ExpiresAt)
	}
	if got.GetCurrency() != "USD" || got.GetTotalCents() != 10000 {
		t.Errorf("total = %d %s, want 10000 USD", got.GetTotalCents(), got.GetCurrency())
	}
	if len(got.GetSeats()) != 2 ||
		got.GetSeats()[0].GetSeatId() != seats[0].String() || got.GetSeats()[1].GetSeatId() != seats[1].String() ||
		got.GetSeats()[0].GetPriceCents() != 5000 {
		t.Errorf("seats = %v, want both at 5000 in seat order", got.GetSeats())
	}
}

func TestGetHold_Errors(t *testing.T) {
	c := grpcClient(t, testdb.Pool(t))
	ctx := context.Background()

	_, err := c.GetHold(ctx, connect.NewRequest(&inventoryv1.GetHoldRequest{HoldId: uuid.NewString()}))
	wantCode(t, err, connect.CodeNotFound)

	_, err = c.GetHold(ctx, connect.NewRequest(&inventoryv1.GetHoldRequest{HoldId: "not-a-uuid"}))
	wantCode(t, err, connect.CodeInvalidArgument)
}

// The same handler also answers the Connect protocol over HTTP/1.1 (curl, browsers, tests).
func TestGetHold_ConnectProtocol(t *testing.T) {
	pool := testdb.Pool(t)
	srv := newServer(t, pool)
	c := inventoryv1connect.NewInventoryServiceClient(http.DefaultClient, srv.URL)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)
	h := newHold(t, pool, uuid.New(), eventID, seats...)

	res, err := c.GetHold(context.Background(), connect.NewRequest(&inventoryv1.GetHoldRequest{HoldId: h.ID.String()}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.GetHoldId() != h.ID.String() {
		t.Errorf("hold_id = %s, want %s", res.Msg.GetHoldId(), h.ID)
	}
}

// ---------- ConfirmHold ----------

func confirm(c inventoryv1connect.InventoryServiceClient, holdID, bookingID string) (inventoryv1.ConfirmHoldResult, error) {
	res, err := c.ConfirmHold(context.Background(), connect.NewRequest(&inventoryv1.ConfirmHoldRequest{
		HoldId: holdID, BookingId: bookingID,
	}))
	if err != nil {
		return 0, err
	}
	return res.Msg.GetResult(), nil
}

func TestConfirmHold(t *testing.T) {
	pool := testdb.Pool(t)
	c := grpcClient(t, pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	h := newHold(t, pool, uuid.New(), eventID, seats...)
	booking := uuid.NewString()

	// Twice: booking retries after a timeout must get the same answer.
	for i := range 2 {
		got, err := confirm(c, h.ID.String(), booking)
		if err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		if got != inventoryv1.ConfirmHoldResult_CONFIRM_HOLD_RESULT_CONFIRMED {
			t.Fatalf("call %d: result = %v, want CONFIRMED", i+1, got)
		}
	}
	for _, seat := range seats {
		if st := seatStatus(t, pool, eventID, seat); st != "BOOKED" {
			t.Errorf("seat = %s, want BOOKED", st)
		}
	}
}

func TestConfirmHold_SeatsLost(t *testing.T) {
	pool := testdb.Pool(t)
	c := grpcClient(t, pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)

	// A's time, grace included, is over, and B takes the seat before A's payment lands.
	a := newHold(t, pool, uuid.New(), eventID, seats...)
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`UPDATE seat_holds SET expires_at = now() - interval '3 minutes' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE tickets SET held_until = now() - interval '1 minute' WHERE hold_id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	newHold(t, pool, uuid.New(), eventID, seats...)

	got, err := confirm(c, a.ID.String(), uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if got != inventoryv1.ConfirmHoldResult_CONFIRM_HOLD_RESULT_SEATS_LOST {
		t.Errorf("result = %v, want SEATS_LOST", got)
	}
	if st := seatStatus(t, pool, eventID, seats[0]); st != "HELD" {
		t.Errorf("seat = %s, want still HELD by B", st)
	}
}

func TestConfirmHold_Errors(t *testing.T) {
	c := grpcClient(t, testdb.Pool(t))

	_, err := confirm(c, uuid.NewString(), uuid.NewString())
	wantCode(t, err, connect.CodeNotFound)

	_, err = confirm(c, uuid.NewString(), "")
	wantCode(t, err, connect.CodeInvalidArgument)
}

// ---------- ReleaseHold ----------

func release(c inventoryv1connect.InventoryServiceClient, holdID, userID string) error {
	_, err := c.ReleaseHold(context.Background(), connect.NewRequest(&inventoryv1.ReleaseHoldRequest{
		HoldId: holdID, UserId: userID,
	}))
	return err
}

func TestReleaseHold(t *testing.T) {
	pool := testdb.Pool(t)
	c := grpcClient(t, pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)
	user := uuid.New()
	h := newHold(t, pool, user, eventID, seats...)

	// Twice: the second call finds it RELEASED and succeeds without doing anything.
	for i := range 2 {
		if err := release(c, h.ID.String(), user.String()); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	if st := seatStatus(t, pool, eventID, seats[0]); st != "AVAILABLE" {
		t.Errorf("seat = %s, want AVAILABLE", st)
	}
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox WHERE aggregate_id = $1 AND event_type = 'HoldReleased'`, h.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("%d HoldReleased events, want 1", n)
	}
}

func TestReleaseHold_Errors(t *testing.T) {
	pool := testdb.Pool(t)
	c := grpcClient(t, pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	owner := uuid.New()

	t.Run("missing hold", func(t *testing.T) {
		wantCode(t, release(c, uuid.NewString(), owner.String()), connect.CodeNotFound)
	})
	t.Run("another user's hold", func(t *testing.T) {
		h := newHold(t, pool, owner, eventID, seats[0])
		wantCode(t, release(c, h.ID.String(), uuid.NewString()), connect.CodeNotFound)
		if st := seatStatus(t, pool, eventID, seats[0]); st != "HELD" {
			t.Errorf("seat = %s, want still HELD", st)
		}
	})
	t.Run("confirmed hold", func(t *testing.T) {
		user := uuid.New()
		h := newHold(t, pool, user, eventID, seats[1])
		if _, err := confirm(c, h.ID.String(), uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		wantCode(t, release(c, h.ID.String(), user.String()), connect.CodeFailedPrecondition)
	})
	t.Run("bad user id", func(t *testing.T) {
		wantCode(t, release(c, uuid.NewString(), "nope"), connect.CodeInvalidArgument)
	})
}

// ---------- unexpected errors ----------

// brokenHolds fails every call like a database outage would.
type brokenHolds struct{}

var errDBDown = errors.New("connection refused (password=secret)")

func (brokenHolds) Get(context.Context, uuid.UUID) (hold.Details, error) {
	return hold.Details{}, errDBDown
}
func (brokenHolds) Confirm(context.Context, uuid.UUID, uuid.UUID) error { return errDBDown }
func (brokenHolds) Release(context.Context, uuid.UUID, uuid.UUID) error { return errDBDown }

func TestInternalErrorsAreHidden(t *testing.T) {
	srv := httptest.NewServer(grpcapi.NewHandler(brokenHolds{}, slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	c := inventoryv1connect.NewInventoryServiceClient(srv.Client(), srv.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.GetHold(ctx, connect.NewRequest(&inventoryv1.GetHoldRequest{HoldId: uuid.NewString()}))
	wantCode(t, err, connect.CodeInternal)
	var cerr *connect.Error
	if errors.As(err, &cerr) && cerr.Message() != "internal error" {
		t.Errorf("message = %q, want the database error kept out", cerr.Message())
	}
}
