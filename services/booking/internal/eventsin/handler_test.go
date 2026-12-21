package eventsin_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/pkg/consume"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/eventsin"
)

type fake struct {
	got []booking.Event
	err error
}

func (f *fake) HandleEvent(_ context.Context, ev booking.Event) error {
	f.got = append(f.got, ev)
	return f.err
}

func msg(typ string, payload any) consume.Message {
	b, _ := json.Marshal(payload)
	return consume.Message{EventID: uuid.New(), EventType: typ, Payload: b}
}

func TestMapsPaymentEvents(t *testing.T) {
	for _, typ := range []string{"PaymentSucceeded", "PaymentFailed", "PaymentRefunded"} {
		f := &fake{}
		b := uuid.New()
		m := msg(typ, map[string]any{"booking_id": b, "payment_id": uuid.New(), "amount_cents": 100})
		if err := eventsin.Handler(f)(context.Background(), m); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if len(f.got) != 1 || f.got[0] != (booking.Event{ID: m.EventID, Type: typ, BookingID: b}) {
			t.Errorf("%s: got %+v", typ, f.got)
		}
	}
}

func TestMapsHoldEvents(t *testing.T) {
	for _, typ := range []string{"HoldReleased", "HoldExpired"} {
		f := &fake{}
		h := uuid.New()
		m := msg(typ, map[string]any{"hold_id": h, "user_id": uuid.New(), "seat_ids": []uuid.UUID{uuid.New()}})
		if err := eventsin.Handler(f)(context.Background(), m); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if len(f.got) != 1 || f.got[0] != (booking.Event{ID: m.EventID, Type: typ, HoldID: h}) {
			t.Errorf("%s: got %+v", typ, f.got)
		}
	}
}

func TestSkipsOtherEvents(t *testing.T) {
	f := &fake{}
	for _, typ := range []string{"SeatsHeld", "SeatsBooked", "Whatever"} {
		if err := eventsin.Handler(f)(context.Background(), msg(typ, map[string]any{"hold_id": uuid.New()})); err != nil {
			t.Errorf("%s: %v", typ, err)
		}
	}
	if len(f.got) != 0 {
		t.Errorf("handled %d events, want 0", len(f.got))
	}
}

func TestErrors(t *testing.T) {
	h := eventsin.Handler(&fake{})
	if err := h(context.Background(), msg("PaymentSucceeded", map[string]any{"hold_id": uuid.New()})); err == nil {
		t.Error("payment event without booking_id: want an error")
	}
	if err := h(context.Background(), msg("HoldExpired", map[string]any{"booking_id": uuid.New()})); err == nil {
		t.Error("hold event without hold_id: want an error")
	}
	if err := h(context.Background(), consume.Message{EventID: uuid.New(), EventType: "PaymentFailed", Payload: []byte(`[]`)}); err == nil {
		t.Error("bad payload: want an error")
	}
	if err := eventsin.Handler(&fake{err: errors.New("db down")})(context.Background(), msg("PaymentFailed", map[string]any{"booking_id": uuid.New()})); err == nil {
		t.Error("HandleEvent failure must be returned, so the message is retried")
	}
}
