// Package notify turns booking events into emails: one email per BookingConfirmed,
// BookingCancelled, BookingExpired and BookingRefunded event.
//
// Delivery is at least once. For each message, in one transaction:
//
//  1. TryMarkProcessed(event_id). 0 rows: already sent, skip.
//  2. Send the email (SMTP).
//  3. InsertNotification (the log row), COMMIT.
//
// If the send fails, the transaction rolls back, nothing is marked, and the consumer retries
// (then DLQs). If the process dies after the send but before COMMIT, the message comes again
// and the email is sent twice. That is the trade-off: a duplicate email is acceptable, a lost
// one is not. The other order (mark and commit, then send) would lose the email instead.
//
// Holding the transaction open during the send also means the processed_messages row is
// locked: a second delivery of the same message (another pod, after a rebalance) waits on
// TryMarkProcessed and then sees 0 rows, instead of sending a second email in parallel.
package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/pkg/consume"
	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/db"
	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/mailer"
)

// Notifier handles booking events.
type Notifier struct {
	pool        *pgxpool.Pool
	mail        mailer.Mailer
	log         *slog.Logger
	sendTimeout time.Duration
}

// New returns a Notifier. The send timeout bounds how long a transaction stays open.
func New(pool *pgxpool.Pool, m mailer.Mailer, log *slog.Logger) *Notifier {
	return &Notifier{pool: pool, mail: m, log: log, sendTimeout: 15 * time.Second}
}

// Handle is the consume.Handler for booking.events. An error means "not sent": the
// consumer retries, then sends the message to booking.events.dlq.
func (n *Notifier) Handle(ctx context.Context, m consume.Message) error {
	if !Handles(m.EventType) {
		return nil // other event types: nothing to send
	}
	var p Payload
	if err := json.Unmarshal(m.Payload, &p); err != nil {
		return fmt.Errorf("decode %s payload: %w", m.EventType, err)
	}
	if p.BookingID == uuid.Nil || p.UserID == uuid.Nil {
		return fmt.Errorf("%s %s has no booking_id or user_id", m.EventType, m.EventID)
	}
	msg, err := Render(m.EventType, m.EventID, p)
	if err != nil {
		return err
	}
	log := n.log.With("event_type", m.EventType, "event_id", m.EventID, "booking_id", p.BookingID)

	tx, err := n.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) // no-op after Commit
	q := db.New(tx)

	rows, err := q.TryMarkProcessed(ctx, m.EventID)
	if err != nil {
		return fmt.Errorf("mark processed: %w", err)
	}
	if rows == 0 {
		log.Info("duplicate message, email already sent")
		return nil
	}

	sendCtx, cancel := context.WithTimeout(ctx, n.sendTimeout)
	defer cancel()
	if err := n.mail.Send(sendCtx, msg); err != nil {
		return fmt.Errorf("send email: %w", err)
	}

	// From here on the email is out. If anything below fails, the message is retried and
	// the email is sent again (at least once, see the package comment). Don't let a
	// shutdown (ctx cancelled) throw away a send that already happened: finish recording it.
	recordCtx, cancelRecord := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelRecord()
	if err := q.InsertNotification(recordCtx, db.InsertNotificationParams{
		MessageID: m.EventID, EventType: m.EventType, BookingID: p.BookingID,
		UserID: p.UserID, Recipient: msg.To, Subject: msg.Subject,
	}); err != nil {
		return fmt.Errorf("record notification: %w", err)
	}
	if err := tx.Commit(recordCtx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	log.Info("email sent", "to", msg.To)
	return nil
}
