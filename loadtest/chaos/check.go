package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The rules the checker enforces. Each violation names one of them.
const (
	RuleNotFinal          = "booking-not-final"       // a booking is still PENDING_PAYMENT
	RuleRefundNotStarted  = "refund-not-started"      // CANCELLED after payment, RefundPayment never accepted
	RuleSeatSoldTwice     = "seat-sold-twice"         // one seat in two CONFIRMED bookings
	RuleHeldPastExpiry    = "ticket-held-past-expiry" // HELD and held_until is over: the sweeper missed it
	RuleStillHeld         = "ticket-still-held"       // HELD, not expired yet: the system has not settled
	RuleHoldNotClosed     = "hold-not-closed"         // seat_holds ACTIVE past expires_at + grace
	RuleBookedNoBooking   = "booked-unknown-booking"  // BOOKED ticket whose booking_id is not in booking's DB
	RuleBookedNotConfirm  = "booked-not-confirmed"    // BOOKED ticket whose booking is not CONFIRMED
	RuleBookedWrongSeat   = "booked-seat-not-in-booking"
	RuleConfirmedNoTicket = "confirmed-without-seat" // CONFIRMED booking whose seat is not BOOKED for it
	RuleOutboxStuck       = "outbox-unpublished"     // outbox row older than the limit, never published
	RuleExpectation       = "driver-expectation"     // what the load driver saw contradicts the final state
)

// finalStatuses are the booking statuses a saga can end in (services/booking/db/migrations).
var finalStatuses = []string{"CONFIRMED", "EXPIRED", "CANCELLED", "REFUNDED"}

// Violation is one broken invariant about one row.
type Violation struct {
	Rule   string
	Detail string
}

// CheckOptions say what to look at.
type CheckOptions struct {
	// EventID limits bookings, tickets and holds to one event. uuid.Nil checks everything.
	EventID uuid.UUID
	// OutboxMaxAge: an unpublished outbox row older than this is a violation.
	OutboxMaxAge time.Duration
	// HoldGrace is how long after expires_at an ACTIVE hold may stay before the sweeper
	// must have closed it (inventory: 2 minutes) plus slack for the sweep interval.
	HoldGrace time.Duration
	// Expectations from the load driver (optional).
	Expectations []Expectation
}

// Querier is what the checker needs from a database: *pgx.Conn and *pgxpool.Pool both fit.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// DBs are the service databases. Payment is optional (nil: skipped).
type DBs struct {
	Booking   Querier
	Inventory Querier
	Payment   Querier
}

type bookingRow struct {
	ID          uuid.UUID
	EventID     uuid.UUID
	Status      string
	ExpiresAt   time.Time
	PaidAt      *time.Time
	RefundReqAt *time.Time
	UpdatedAt   time.Time
	Seats       []uuid.UUID
}

type ticketRow struct {
	EventID   uuid.UUID
	SeatID    uuid.UUID
	Status    string
	HoldID    *uuid.UUID
	HeldUntil *time.Time
	BookingID *uuid.UUID
}

// Summary counts rows by status, for the report.
type Summary struct {
	Bookings map[string]int
	Tickets  map[string]int
}

// Check reads the databases and returns every broken invariant. An error means the check
// could not run (connection, missing table), not that an invariant failed.
func Check(ctx context.Context, dbs DBs, opt CheckOptions) ([]Violation, Summary, error) {
	sum := Summary{Bookings: map[string]int{}, Tickets: map[string]int{}}
	var out []Violation
	add := func(rule, format string, args ...any) {
		out = append(out, Violation{Rule: rule, Detail: fmt.Sprintf(format, args...)})
	}

	bookings, err := loadBookings(ctx, dbs.Booking, opt.EventID)
	if err != nil {
		return nil, sum, fmt.Errorf("booking db: %w", err)
	}
	tickets, err := loadTickets(ctx, dbs.Inventory, opt.EventID)
	if err != nil {
		return nil, sum, fmt.Errorf("inventory db: %w", err)
	}
	now, err := dbNow(ctx, dbs.Inventory)
	if err != nil {
		return nil, sum, fmt.Errorf("inventory db: %w", err)
	}

	byID := make(map[uuid.UUID]*bookingRow, len(bookings))
	for i := range bookings {
		b := &bookings[i]
		byID[b.ID] = b
		sum.Bookings[b.Status]++
	}

	// 1. Every booking is in a final state.
	for _, b := range bookings {
		if !slices.Contains(finalStatuses, b.Status) {
			when := fmt.Sprintf("expired %s ago", now.Sub(b.ExpiresAt).Round(time.Second))
			if b.ExpiresAt.After(now) {
				when = fmt.Sprintf("expires in %s", b.ExpiresAt.Sub(now).Round(time.Second))
			}
			add(RuleNotFinal, "booking %s is %s (%s)", b.ID, b.Status, when)
		}
		if b.Status == "CANCELLED" && b.PaidAt != nil && b.RefundReqAt == nil {
			add(RuleRefundNotStarted, "booking %s was paid and CANCELLED %s ago, but RefundPayment was never accepted",
				b.ID, now.Sub(b.UpdatedAt).Round(time.Second))
		}
	}

	// 2. No seat in two CONFIRMED bookings (the booking side of "never sold twice").
	type seatKey struct{ event, seat uuid.UUID }
	confirmedBy := map[seatKey][]uuid.UUID{}
	for _, b := range bookings {
		if b.Status != "CONFIRMED" {
			continue
		}
		for _, s := range b.Seats {
			k := seatKey{b.EventID, s}
			confirmedBy[k] = append(confirmedBy[k], b.ID)
		}
	}
	for k, ids := range confirmedBy {
		if len(ids) > 1 {
			add(RuleSeatSoldTwice, "seat %s of event %s is in %d CONFIRMED bookings: %s", k.seat, k.event, len(ids), joinIDs(ids))
		}
	}

	// 3. Tickets: BOOKED or AVAILABLE only, and BOOKED only for a CONFIRMED booking that has the seat.
	ticketByKey := make(map[seatKey]ticketRow, len(tickets))
	for _, t := range tickets {
		sum.Tickets[t.Status]++
		ticketByKey[seatKey{t.EventID, t.SeatID}] = t
		switch t.Status {
		case "HELD":
			if t.HeldUntil != nil && t.HeldUntil.Before(now) {
				add(RuleHeldPastExpiry, "seat %s of event %s is HELD by hold %s, held_until was %s ago",
					t.SeatID, t.EventID, idOrNil(t.HoldID), now.Sub(*t.HeldUntil).Round(time.Second))
			} else {
				add(RuleStillHeld, "seat %s of event %s is still HELD by hold %s (until %s): not settled",
					t.SeatID, t.EventID, idOrNil(t.HoldID), timeOrNil(t.HeldUntil))
			}
		case "BOOKED":
			if t.BookingID == nil {
				add(RuleBookedNoBooking, "seat %s of event %s is BOOKED with no booking_id", t.SeatID, t.EventID)
				continue
			}
			b, ok := byID[*t.BookingID]
			if !ok {
				// With an event filter the booking is still found: it has the same event.
				add(RuleBookedNoBooking, "seat %s of event %s is BOOKED by booking %s, which booking's DB does not have",
					t.SeatID, t.EventID, *t.BookingID)
				continue
			}
			if b.Status != "CONFIRMED" {
				add(RuleBookedNotConfirm, "seat %s of event %s is BOOKED by booking %s, which is %s",
					t.SeatID, t.EventID, b.ID, b.Status)
			}
			if b.EventID != t.EventID || !slices.Contains(b.Seats, t.SeatID) {
				add(RuleBookedWrongSeat, "seat %s of event %s is BOOKED by booking %s, which does not contain that seat",
					t.SeatID, t.EventID, b.ID)
			}
		}
	}

	// 4. Every CONFIRMED booking actually owns its seats in inventory.
	for _, b := range bookings {
		if b.Status != "CONFIRMED" {
			continue
		}
		for _, s := range b.Seats {
			t, ok := ticketByKey[seatKey{b.EventID, s}]
			switch {
			case !ok:
				add(RuleConfirmedNoTicket, "booking %s is CONFIRMED, but inventory has no ticket for seat %s", b.ID, s)
			case t.Status != "BOOKED" || t.BookingID == nil || *t.BookingID != b.ID:
				add(RuleConfirmedNoTicket, "booking %s is CONFIRMED, but seat %s is %s (booking_id %s)",
					b.ID, s, t.Status, idOrNil(t.BookingID))
			}
		}
	}

	// 5. Holds the sweeper should have closed.
	stale, err := staleHolds(ctx, dbs.Inventory, opt.EventID, opt.HoldGrace)
	if err != nil {
		return nil, sum, fmt.Errorf("inventory db: %w", err)
	}
	for _, s := range stale {
		add(RuleHoldNotClosed, "%s", s)
	}

	// 6. Outboxes are drained.
	for _, o := range []struct {
		name string
		q    Querier
	}{{"booking", dbs.Booking}, {"inventory", dbs.Inventory}, {"payment", dbs.Payment}} {
		if o.q == nil {
			continue
		}
		rows, err := stuckOutbox(ctx, o.q, opt.OutboxMaxAge)
		if err != nil {
			return nil, sum, fmt.Errorf("%s db: %w", o.name, err)
		}
		for _, r := range rows {
			add(RuleOutboxStuck, "%s outbox: %s", o.name, r)
		}
	}

	// 7. What the driver saw must still be true.
	for _, e := range opt.Expectations {
		b, ok := byID[e.BookingID]
		if !ok {
			if opt.EventID == uuid.Nil || e.EventID == opt.EventID {
				add(RuleExpectation, "the driver created booking %s, but booking's DB does not have it", e.BookingID)
			}
			continue
		}
		if len(e.AllowedFinal) > 0 && !slices.Contains(e.AllowedFinal, b.Status) {
			add(RuleExpectation, "booking %s: the driver saw %q, so it must end in %s, but it is %s",
				b.ID, e.Why, strings.Join(e.AllowedFinal, "/"), b.Status)
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Rule < out[j].Rule })
	return out, sum, nil
}

func loadBookings(ctx context.Context, q Querier, event uuid.UUID) ([]bookingRow, error) {
	rows, err := q.Query(ctx, `
		SELECT b.id, b.event_id, b.status, b.expires_at, b.paid_at, b.refund_requested_at, b.updated_at,
		       coalesce(array_agg(i.seat_id) FILTER (WHERE i.seat_id IS NOT NULL), '{}')::uuid[]
		FROM bookings b
		LEFT JOIN booking_items i ON i.booking_id = b.id
		WHERE $1::uuid IS NULL OR b.event_id = $1
		GROUP BY b.id`, nilIfZero(event))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (bookingRow, error) {
		var b bookingRow
		err := r.Scan(&b.ID, &b.EventID, &b.Status, &b.ExpiresAt, &b.PaidAt, &b.RefundReqAt, &b.UpdatedAt, &b.Seats)
		return b, err
	})
}

func loadTickets(ctx context.Context, q Querier, event uuid.UUID) ([]ticketRow, error) {
	rows, err := q.Query(ctx, `
		SELECT event_id, seat_id, status, hold_id, held_until, booking_id
		FROM tickets
		WHERE $1::uuid IS NULL OR event_id = $1`, nilIfZero(event))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ticketRow, error) {
		var t ticketRow
		err := r.Scan(&t.EventID, &t.SeatID, &t.Status, &t.HoldID, &t.HeldUntil, &t.BookingID)
		return t, err
	})
}

func staleHolds(ctx context.Context, q Querier, event uuid.UUID, grace time.Duration) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT id, event_id, expires_at, now() - expires_at
		FROM seat_holds
		WHERE status = 'ACTIVE' AND expires_at < now() - make_interval(secs => $2)
		  AND ($1::uuid IS NULL OR event_id = $1)
		ORDER BY expires_at`, nilIfZero(event), grace.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var id, ev uuid.UUID
		var exp time.Time
		var age time.Duration
		if err := r.Scan(&id, &ev, &exp, &age); err != nil {
			return "", err
		}
		return fmt.Sprintf("hold %s of event %s is still ACTIVE, expired %s ago", id, ev, age.Round(time.Second)), nil
	})
}

func stuckOutbox(ctx context.Context, q Querier, maxAge time.Duration) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT id, event_type, aggregate_id, now() - created_at
		FROM outbox
		WHERE published_at IS NULL AND created_at < now() - make_interval(secs => $1)
		ORDER BY created_at`, maxAge.Seconds())
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42P01" { // undefined_table: service has no outbox (yet)
			return nil, nil
		}
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var id, agg uuid.UUID
		var typ string
		var age time.Duration
		if err := r.Scan(&id, &typ, &agg, &age); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s %s (aggregate %s) unpublished for %s", typ, id, agg, age.Round(time.Second)), nil
	})
}

func dbNow(ctx context.Context, q Querier) (time.Time, error) {
	rows, err := q.Query(ctx, `SELECT now()`)
	if err != nil {
		return time.Time{}, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowTo[time.Time])
}

// PrintReport writes the summary and the violations, grouped by rule, at most max per rule.
func PrintReport(w io.Writer, vs []Violation, sum Summary, max int) {
	fmt.Fprintf(w, "bookings: %s\n", formatCounts(sum.Bookings))
	fmt.Fprintf(w, "tickets:  %s\n", formatCounts(sum.Tickets))
	if len(vs) == 0 {
		fmt.Fprintln(w, "OK: every invariant holds")
		return
	}
	byRule := map[string][]Violation{}
	var rules []string
	for _, v := range vs {
		if _, ok := byRule[v.Rule]; !ok {
			rules = append(rules, v.Rule)
		}
		byRule[v.Rule] = append(byRule[v.Rule], v)
	}
	fmt.Fprintf(w, "FAIL: %d violation(s) of %d rule(s)\n", len(vs), len(rules))
	for _, r := range rules {
		list := byRule[r]
		fmt.Fprintf(w, "\n[%s] %d\n", r, len(list))
		for i, v := range list {
			if max > 0 && i == max {
				fmt.Fprintf(w, "  ... and %d more\n", len(list)-max)
				break
			}
			fmt.Fprintf(w, "  - %s\n", v.Detail)
		}
	}
}

// countByRule is the one-line progress shown while waiting.
func countByRule(vs []Violation) string {
	m := map[string]int{}
	for _, v := range vs {
		m[v.Rule]++
	}
	return formatCounts(m)
}

func formatCounts(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

func nilIfZero(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func idOrNil(id *uuid.UUID) string {
	if id == nil {
		return "NULL"
	}
	return id.String()
}

func timeOrNil(t *time.Time) string {
	if t == nil {
		return "NULL"
	}
	return t.UTC().Format(time.RFC3339)
}

func joinIDs(ids []uuid.UUID) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = id.String()
	}
	return strings.Join(s, ", ")
}
