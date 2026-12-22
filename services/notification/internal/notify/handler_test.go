package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/pkg/consume"
	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/db"
	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/mailer"
	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// fakeMailer records what it sends. failNext fails that many sends; delay slows each send.
type fakeMailer struct {
	mu       sync.Mutex
	sent     []mailer.Message
	failNext int
	delay    time.Duration
}

func (f *fakeMailer) Send(ctx context.Context, m mailer.Message) error {
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failNext > 0 {
		f.failNext--
		return errors.New("smtp: 451 try again later")
	}
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeMailer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

// fakeDirectory knows every user except the ones in unknown; err fails every lookup.
type fakeDirectory struct {
	unknown map[uuid.UUID]bool
	err     error
}

func (f fakeDirectory) Lookup(_ context.Context, id uuid.UUID) (Recipient, error) {
	if f.err != nil {
		return Recipient{}, f.err
	}
	if f.unknown[id] {
		return Recipient{}, ErrUnknownUser
	}
	return addressOf(id), nil
}

func addressOf(id uuid.UUID) Recipient {
	return Recipient{Email: "u-" + id.String()[:8] + "@example.com", Username: "u-" + id.String()[:8]}
}

func newNotifier(t *testing.T, m mailer.Mailer) *Notifier {
	return newNotifierWith(t, m, fakeDirectory{})
}

func newNotifierWith(t *testing.T, m mailer.Mailer, d Directory) *Notifier {
	return New(testdb.Pool(t), m, d, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func message(t *testing.T, typ string, p Payload) consume.Message {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return consume.Message{
		Topic: "booking.events", EventID: uuid.New(), EventType: typ,
		AggregateID: p.BookingID, OccurredAt: time.Now(), Payload: b,
	}
}

// freshPayload has a random booking ID, so tests don't see each other's rows.
func freshPayload() Payload {
	p := samplePayload()
	p.BookingID = uuid.New()
	return p
}

func logged(t *testing.T, bookingID uuid.UUID) []db.Notification {
	t.Helper()
	rows, err := db.New(testdb.Pool(t)).ListNotificationsByBooking(context.Background(), bookingID)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestHandleSendsAndRecords(t *testing.T) {
	ctx := context.Background()
	fm := &fakeMailer{}
	n := newNotifier(t, fm)
	p := freshPayload()
	m := message(t, EventBookingConfirmed, p)

	if err := n.Handle(ctx, m); err != nil {
		t.Fatal(err)
	}
	if fm.count() != 1 {
		t.Fatalf("sent %d emails, want 1", fm.count())
	}
	if got := fm.sent[0]; got.ID != m.EventID.String() || got.To != addressOf(p.UserID).Email {
		t.Fatalf("sent %+v", got)
	}
	rows := logged(t, p.BookingID)
	if len(rows) != 1 || rows[0].MessageID != m.EventID || rows[0].EventType != EventBookingConfirmed ||
		rows[0].Recipient != addressOf(p.UserID).Email || rows[0].Subject != fm.sent[0].Subject {
		t.Fatalf("notifications = %+v", rows)
	}
}

func TestHandleDuplicateSendsOnce(t *testing.T) {
	ctx := context.Background()
	fm := &fakeMailer{}
	n := newNotifier(t, fm)
	p := freshPayload()
	m := message(t, EventBookingExpired, p)

	for range 3 {
		if err := n.Handle(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if fm.count() != 1 {
		t.Fatalf("sent %d emails for one message delivered 3 times, want 1", fm.count())
	}
	if rows := logged(t, p.BookingID); len(rows) != 1 {
		t.Fatalf("%d notification rows, want 1", len(rows))
	}

	// A different event about the same booking is a different email.
	if err := n.Handle(ctx, message(t, EventBookingRefunded, p)); err != nil {
		t.Fatal(err)
	}
	if fm.count() != 2 {
		t.Fatalf("sent %d emails, want 2", fm.count())
	}
}

func TestHandleConcurrentDuplicatesSendOnce(t *testing.T) {
	// Two pods get the same message at once (e.g. during a rebalance). The first holds the
	// processed_messages row while it sends; the second waits on it, then skips.
	fm := &fakeMailer{delay: 200 * time.Millisecond}
	n := newNotifier(t, fm)
	p := freshPayload()
	m := message(t, EventBookingConfirmed, p)

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { errs <- n.Handle(context.Background(), m) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if fm.count() != 1 {
		t.Fatalf("sent %d emails, want 1", fm.count())
	}
}

func TestHandleSendFailureIsRetried(t *testing.T) {
	ctx := context.Background()
	fm := &fakeMailer{failNext: 1}
	n := newNotifier(t, fm)
	p := freshPayload()
	m := message(t, EventBookingCancelled, p)

	if err := n.Handle(ctx, m); err == nil {
		t.Fatal("want an error when the send fails, so the consumer retries")
	}
	if rows := logged(t, p.BookingID); len(rows) != 0 {
		t.Fatalf("a failed send was recorded: %+v", rows)
	}
	var processed bool
	if err := testdb.Pool(t).QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM processed_messages WHERE message_id = $1)`, m.EventID).Scan(&processed); err != nil {
		t.Fatal(err)
	}
	if processed {
		t.Fatal("a failed send was marked processed: the retry would skip it and the email is lost")
	}

	if err := n.Handle(ctx, m); err != nil { // the consumer's retry
		t.Fatal(err)
	}
	if fm.count() != 1 || len(logged(t, p.BookingID)) != 1 {
		t.Fatalf("after retry: sent %d, logged %d; want 1 and 1", fm.count(), len(logged(t, p.BookingID)))
	}
}

func TestHandleSkipsOtherEventTypes(t *testing.T) {
	fm := &fakeMailer{}
	n := newNotifier(t, fm)
	p := freshPayload()
	m := message(t, "BookingCreated", p)
	m.Payload = json.RawMessage(`not even json`) // not read for skipped types
	if err := n.Handle(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if fm.count() != 0 {
		t.Fatalf("sent %d emails for an unknown type", fm.count())
	}
}

func TestHandleBadPayload(t *testing.T) {
	fm := &fakeMailer{}
	n := newNotifier(t, fm)

	bad := message(t, EventBookingConfirmed, freshPayload())
	bad.Payload = json.RawMessage(`{"booking_id": 42}`)
	if err := n.Handle(context.Background(), bad); err == nil {
		t.Fatal("undecodable payload: want an error (it ends in the DLQ)")
	}

	noUser := freshPayload()
	noUser.UserID = uuid.Nil
	if err := n.Handle(context.Background(), message(t, EventBookingConfirmed, noUser)); err == nil {
		t.Fatal("no user_id: want an error")
	}
	if fm.count() != 0 {
		t.Fatalf("sent %d emails", fm.count())
	}
}

func TestHandleUnknownUserIsSkipped(t *testing.T) {
	fm := &fakeMailer{}
	p := freshPayload()
	n := newNotifierWith(t, fm, fakeDirectory{unknown: map[uuid.UUID]bool{p.UserID: true}})
	if err := n.Handle(context.Background(), message(t, EventBookingConfirmed, p)); err != nil {
		t.Fatalf("unknown user: %v, want nil (skip, no DLQ)", err)
	}
	if fm.count() != 0 || len(logged(t, p.BookingID)) != 0 {
		t.Fatal("sent or recorded an email for an unknown user")
	}
}

func TestHandleUserServiceDownIsRetried(t *testing.T) {
	fm := &fakeMailer{}
	p := freshPayload()
	m := message(t, EventBookingConfirmed, p)
	down := newNotifierWith(t, fm, fakeDirectory{err: errors.New("unavailable: connection refused")})
	if err := down.Handle(context.Background(), m); err == nil {
		t.Fatal("user service down: want an error so the consumer retries")
	}
	// Nothing was marked processed, so the retry sends the email.
	if err := newNotifier(t, fm).Handle(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if fm.count() != 1 {
		t.Fatalf("sent %d emails, want 1", fm.count())
	}
}
