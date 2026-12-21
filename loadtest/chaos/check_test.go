package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The checker is tested against throwaway databases on the compose Postgres, built from the
// services' real migrations, so a schema change that breaks the checker fails here.
//
//	docker compose up -d postgres && go test ./...
//
// TEST_ADMIN_DB_URL overrides the server; without a reachable server the tests are skipped.

var (
	event  = uuid.MustParse("e0000000-0000-0000-0000-000000000001")
	other  = uuid.MustParse("e0000000-0000-0000-0000-000000000002")
	user   = uuid.MustParse("a0000000-0000-0000-0000-000000000001")
	seat   = func(n int) uuid.UUID { return uuid.MustParse(fmt.Sprintf("50000000-0000-0000-0000-%012d", n)) }
	hold   = func(n int) uuid.UUID { return uuid.MustParse(fmt.Sprintf("40000000-0000-0000-0000-%012d", n)) }
	bookID = func(n int) uuid.UUID { return uuid.MustParse(fmt.Sprintf("b0000000-0000-0000-0000-%012d", n)) }
)

type testDBs struct {
	booking, inventory, payment *pgx.Conn
}

func setup(t *testing.T) testDBs {
	t.Helper()
	ctx := context.Background()
	adminURL := env("TEST_ADMIN_DB_URL", "postgres://ticketrush:ticketrush@localhost:5432/postgres?sslmode=disable")
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Skipf("no Postgres at %s (docker compose up -d postgres): %v", adminURL, err)
	}
	t.Cleanup(func() { admin.Close(ctx) })

	prefix := fmt.Sprintf("chaos_check_test_%d", os.Getpid())
	var out testDBs
	for _, d := range []struct {
		name       string
		migrations string
		dst        **pgx.Conn
	}{
		{"booking", "../../services/booking/db/migrations", &out.booking},
		{"inventory", "../../services/inventory/db/migrations", &out.inventory},
		{"payment", "", &out.payment}, // empty: a service without an outbox table
	} {
		name := prefix + "_" + d.name
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		t.Cleanup(func() {
			if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
				t.Errorf("drop %s: %v", name, err)
			}
		})
		cfg, err := pgx.ParseConfig(adminURL)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Database = name
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			t.Fatalf("connect %s: %v", name, err)
		}
		t.Cleanup(func() { conn.Close(ctx) })
		if d.migrations != "" {
			files, _ := filepath.Glob(filepath.Join(d.migrations, "*.up.sql"))
			sort.Strings(files)
			if len(files) == 0 {
				t.Fatalf("no migrations in %s", d.migrations)
			}
			for _, f := range files {
				sql, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(ctx, string(sql)); err != nil {
					t.Fatalf("apply %s: %v", f, err)
				}
			}
		}
		*d.dst = conn
	}
	return out
}

func mustExec(t *testing.T, c *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
}

func addBooking(t *testing.T, db *pgx.Conn, id, ev uuid.UUID, status string, paid, refundReq bool, seats ...uuid.UUID) {
	t.Helper()
	mustExec(t, db, `
		INSERT INTO bookings (id, user_id, event_id, hold_id, status, total_cents, currency, idempotency_key,
		                      expires_at, paid_at, refund_requested_at)
		VALUES ($1, $2, $3, gen_random_uuid(), $4, 5000, 'USD', $7, now() - interval '20 minutes',
		        CASE WHEN $5 THEN now() - interval '15 minutes' END, CASE WHEN $6 THEN now() END)`,
		id, user, ev, status, paid, refundReq, id.String())
	for _, s := range seats {
		mustExec(t, db, `INSERT INTO booking_items (booking_id, seat_id, price_cents) VALUES ($1, $2, 2500)`, id, s)
	}
}

func addHold(t *testing.T, db *pgx.Conn, id uuid.UUID, status string, expiresIn time.Duration, seats ...uuid.UUID) {
	t.Helper()
	mustExec(t, db, `
		INSERT INTO seat_holds (id, user_id, event_id, seat_ids, status, idempotency_key, expires_at)
		VALUES ($1, gen_random_uuid(), $2, $3, $4, $6, now() + make_interval(secs => $5))`,
		id, event, seats, status, expiresIn.Seconds(), id.String())
}

func setTicket(t *testing.T, db *pgx.Conn, s uuid.UUID, status string, h *uuid.UUID, heldUntil *time.Duration, b *uuid.UUID) {
	t.Helper()
	var until *float64
	if heldUntil != nil {
		v := heldUntil.Seconds()
		until = &v
	}
	mustExec(t, db, `
		UPDATE tickets SET status = $2, hold_id = $3,
		       held_until = CASE WHEN $4::float8 IS NULL THEN NULL ELSE now() + make_interval(secs => $4) END,
		       booking_id = $5
		WHERE event_id = $6 AND seat_id = $1`, s, status, h, until, b, event)
}

// seedGood writes a settled system: one of each final state, seats matching.
//
//	b1 CONFIRMED  seats 1,2  BOOKED by b1 (hold 1 CONFIRMED)
//	b2 EXPIRED    seat 3     AVAILABLE    (hold 2 EXPIRED)
//	b3 CANCELLED  seat 4     AVAILABLE    paid, refund requested
//	b4 REFUNDED   seat 5     AVAILABLE
//	seat 6 never sold; outboxes: published rows, and one fresh unpublished row each.
func seedGood(t *testing.T, d testDBs) {
	t.Helper()
	mustExec(t, d.inventory, `INSERT INTO tickets (event_id, seat_id, price_cents, currency)
		SELECT $1, ('50000000-0000-0000-0000-' || lpad(n::text, 12, '0'))::uuid, 2500, 'USD'
		FROM generate_series(1, 6) n`, event)
	addHold(t, d.inventory, hold(1), "CONFIRMED", -30*time.Minute, seat(1), seat(2))
	addHold(t, d.inventory, hold(2), "EXPIRED", -30*time.Minute, seat(3))
	h1, b1 := hold(1), bookID(1)
	setTicket(t, d.inventory, seat(1), "BOOKED", &h1, nil, &b1)
	setTicket(t, d.inventory, seat(2), "BOOKED", &h1, nil, &b1)

	addBooking(t, d.booking, bookID(1), event, "CONFIRMED", true, false, seat(1), seat(2))
	addBooking(t, d.booking, bookID(2), event, "EXPIRED", false, false, seat(3))
	addBooking(t, d.booking, bookID(3), event, "CANCELLED", true, true, seat(4))
	addBooking(t, d.booking, bookID(4), event, "REFUNDED", true, true, seat(5))

	for _, db := range []*pgx.Conn{d.booking, d.inventory} {
		mustExec(t, db, `INSERT INTO outbox (aggregate_id, event_type, payload, created_at, published_at)
			VALUES (gen_random_uuid(), 'Old', '{}', now() - interval '1 hour', now() - interval '59 minutes')`)
		mustExec(t, db, `INSERT INTO outbox (aggregate_id, event_type, payload) VALUES (gen_random_uuid(), 'Fresh', '{}')`)
	}
}

func reset(t *testing.T, d testDBs) {
	t.Helper()
	mustExec(t, d.booking, `TRUNCATE bookings, booking_items, outbox, processed_messages`)
	mustExec(t, d.inventory, `TRUNCATE tickets, seat_holds, outbox, processed_messages`)
}

func rules(vs []Violation) []string {
	var out []string
	for _, v := range vs {
		if !slices.Contains(out, v.Rule) {
			out = append(out, v.Rule)
		}
	}
	sort.Strings(out)
	return out
}

func TestCheck(t *testing.T) {
	d := setup(t)
	dbs := DBs{Booking: d.booking, Inventory: d.inventory, Payment: d.payment}
	opt := CheckOptions{OutboxMaxAge: time.Minute, HoldGrace: 3 * time.Minute}
	past, future := -time.Minute, 10*time.Minute

	cases := []struct {
		name   string
		mutate func(t *testing.T)
		opt    func(o *CheckOptions)
		want   []string
	}{
		{name: "settled system passes", mutate: func(*testing.T) {}},
		{
			name: "booking left PENDING_PAYMENT",
			mutate: func(t *testing.T) {
				addBooking(t, d.booking, bookID(9), event, "PENDING_PAYMENT", false, false, seat(6))
			},
			want: []string{RuleNotFinal},
		},
		{
			name: "paid booking cancelled without a refund",
			mutate: func(t *testing.T) {
				mustExec(t, d.booking, `UPDATE bookings SET refund_requested_at = NULL WHERE id = $1`, bookID(3))
			},
			want: []string{RuleRefundNotStarted},
		},
		{
			name: "seat in two confirmed bookings",
			mutate: func(t *testing.T) {
				addBooking(t, d.booking, bookID(9), event, "CONFIRMED", true, false, seat(1))
			},
			// b9 says it has seat 1, but inventory booked seat 1 for b1.
			want: []string{RuleConfirmedNoTicket, RuleSeatSoldTwice},
		},
		{
			name: "ticket HELD past its expiry, hold still ACTIVE",
			mutate: func(t *testing.T) {
				addHold(t, d.inventory, hold(6), "ACTIVE", -10*time.Minute, seat(6))
				h := hold(6)
				setTicket(t, d.inventory, seat(6), "HELD", &h, &past, nil)
			},
			want: []string{RuleHoldNotClosed, RuleHeldPastExpiry},
		},
		{
			name: "ticket still HELD (not settled)",
			mutate: func(t *testing.T) {
				addHold(t, d.inventory, hold(6), "ACTIVE", 8*time.Minute, seat(6))
				h := hold(6)
				setTicket(t, d.inventory, seat(6), "HELD", &h, &future, nil)
			},
			want: []string{RuleStillHeld},
		},
		{
			name: "ticket BOOKED by a booking that does not exist",
			mutate: func(t *testing.T) {
				b := uuid.New()
				setTicket(t, d.inventory, seat(6), "BOOKED", nil, nil, &b)
			},
			want: []string{RuleBookedNoBooking},
		},
		{
			name: "ticket BOOKED by a cancelled booking (seat never freed)",
			mutate: func(t *testing.T) {
				b := bookID(3)
				setTicket(t, d.inventory, seat(4), "BOOKED", nil, nil, &b)
			},
			want: []string{RuleBookedNotConfirm},
		},
		{
			name: "ticket BOOKED by a confirmed booking without that seat",
			mutate: func(t *testing.T) {
				b := bookID(1)
				setTicket(t, d.inventory, seat(6), "BOOKED", nil, nil, &b)
			},
			want: []string{RuleBookedWrongSeat},
		},
		{
			name:   "confirmed booking whose seat is AVAILABLE",
			mutate: func(t *testing.T) { setTicket(t, d.inventory, seat(2), "AVAILABLE", nil, nil, nil) },
			want:   []string{RuleConfirmedNoTicket},
		},
		{
			name: "old unpublished outbox rows",
			mutate: func(t *testing.T) {
				for _, db := range []*pgx.Conn{d.booking, d.inventory} {
					mustExec(t, db, `INSERT INTO outbox (aggregate_id, event_type, payload, created_at)
						VALUES (gen_random_uuid(), 'Stuck', '{}', now() - interval '5 minutes')`)
				}
			},
			want: []string{RuleOutboxStuck},
		},
		{
			name:   "driver expectation broken",
			mutate: func(*testing.T) {},
			opt: func(o *CheckOptions) {
				o.Expectations = []Expectation{
					{BookingID: bookID(1), EventID: event, Why: "pay answered CONFIRMED", AllowedFinal: []string{"CONFIRMED"}},
					{BookingID: bookID(2), EventID: event, Why: "pay answered CONFIRMED", AllowedFinal: []string{"CONFIRMED"}},
				}
			},
			want: []string{RuleExpectation},
		},
		{
			name:   "driver booking missing",
			mutate: func(*testing.T) {},
			opt: func(o *CheckOptions) {
				o.Expectations = []Expectation{{BookingID: uuid.New(), EventID: event, AllowedFinal: []string{"CONFIRMED"}}}
			},
			want: []string{RuleExpectation},
		},
		{
			name: "event filter ignores other events",
			mutate: func(t *testing.T) {
				addBooking(t, d.booking, bookID(9), other, "PENDING_PAYMENT", false, false, seat(1))
			},
			opt: func(o *CheckOptions) { o.EventID = event },
		},
		{
			name: "no filter sees other events",
			mutate: func(t *testing.T) {
				addBooking(t, d.booking, bookID(9), other, "PENDING_PAYMENT", false, false, seat(1))
			},
			want: []string{RuleNotFinal},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reset(t, d)
			seedGood(t, d)
			tc.mutate(t)
			o := opt
			if tc.opt != nil {
				tc.opt(&o)
			}
			vs, sum, err := Check(context.Background(), dbs, o)
			if err != nil {
				t.Fatalf("Check: %v", err)
			}
			if got := rules(vs); !slices.Equal(got, tc.want) {
				var b strings.Builder
				PrintReport(&b, vs, sum, 0)
				t.Fatalf("rules = %v, want %v\n%s", got, tc.want, b.String())
			}
		})
	}
}

func TestReport(t *testing.T) {
	var b strings.Builder
	PrintReport(&b, nil, Summary{Bookings: map[string]int{"CONFIRMED": 2}}, 5)
	if !strings.Contains(b.String(), "OK: every invariant holds") {
		t.Fatalf("clean report: %q", b.String())
	}
	b.Reset()
	vs := []Violation{{RuleNotFinal, "a"}, {RuleNotFinal, "b"}, {RuleNotFinal, "c"}, {RuleOutboxStuck, "d"}}
	PrintReport(&b, vs, Summary{}, 2)
	for _, want := range []string{"FAIL: 4 violation(s) of 2 rule(s)", "[booking-not-final] 3", "... and 1 more", "[outbox-unpublished] 1"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("report misses %q:\n%s", want, b.String())
		}
	}
}

func TestParseMix(t *testing.T) {
	m, err := parseMix("pay=3, unpaid=1")
	if err != nil || m[actPay] != 3 || m[actUnpaid] != 1 {
		t.Fatalf("parseMix = %v, %v", m, err)
	}
	for _, bad := range []string{"pay", "fly=1", "pay=-1", "pay=0"} {
		if _, err := parseMix(bad); err == nil {
			t.Errorf("parseMix(%q) should fail", bad)
		}
	}
}
