package bookingevents_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/pkg/consume"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/bookingevents"
)

type fakeReleaser struct {
	calls     int
	messageID uuid.UUID
	bookingID uuid.UUID
	err       error
}

func (f *fakeReleaser) ReleaseBooked(_ context.Context, messageID, bookingID uuid.UUID) (int64, error) {
	f.calls++
	f.messageID, f.bookingID = messageID, bookingID
	return 2, f.err
}

func msg(t *testing.T, typ string, payload any) consume.Message {
	t.Helper()
	b, _ := json.Marshal(payload)
	return consume.Message{EventID: uuid.New(), EventType: typ, Payload: b}
}

func handler(f *fakeReleaser) consume.Handler {
	return bookingevents.Handler(f, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestPaidCancellationFreesSeats(t *testing.T) {
	f := &fakeReleaser{}
	booking := uuid.New()
	m := msg(t, "BookingCancelled", map[string]any{"booking_id": booking, "paid": true, "reason": "USER_CANCELLED"})

	if err := handler(f)(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if f.calls != 1 || f.bookingID != booking || f.messageID != m.EventID {
		t.Errorf("got %+v, want one call for booking %s with the event ID", f, booking)
	}
}

func TestSkipped(t *testing.T) {
	for name, m := range map[string]consume.Message{
		"unpaid cancellation": msg(t, "BookingCancelled", map[string]any{"booking_id": uuid.New(), "paid": false}),
		"confirmed":           msg(t, "BookingConfirmed", map[string]any{"booking_id": uuid.New()}),
		"unknown type":        msg(t, "SomethingNew", map[string]any{}),
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeReleaser{}
			if err := handler(f)(context.Background(), m); err != nil || f.calls != 0 {
				t.Errorf("err %v, %d calls; want nil, 0", err, f.calls)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	bad := consume.Message{EventID: uuid.New(), EventType: "BookingCancelled", Payload: []byte(`"nope"`)}
	if err := handler(&fakeReleaser{})(context.Background(), bad); err == nil {
		t.Error("bad payload: want an error (so it ends up in the DLQ)")
	}
	noID := msg(t, "BookingCancelled", map[string]any{"paid": true})
	if err := handler(&fakeReleaser{})(context.Background(), noID); err == nil {
		t.Error("missing booking_id: want an error")
	}
	f := &fakeReleaser{err: errors.New("db down")}
	if err := handler(f)(context.Background(), msg(t, "BookingCancelled", map[string]any{"booking_id": uuid.New(), "paid": true})); err == nil {
		t.Error("release failure: want the error back, so the message is retried")
	}
}
