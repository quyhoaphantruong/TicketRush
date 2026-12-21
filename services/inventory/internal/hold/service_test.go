package hold_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// ---------- helpers ----------

func newKey() string { return uuid.NewString() }

func sorted(ids []uuid.UUID) []uuid.UUID {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b uuid.UUID) int { return compareUUID(a, b) })
	return out
}

func compareUUID(a, b uuid.UUID) int {
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// seatTaken returns the SeatTakenError inside err, if any.
func seatTaken(err error) (hold.SeatTakenError, bool) {
	var ste hold.SeatTakenError
	ok := errors.As(err, &ste)
	return ste, ok
}

// isDeadlock reports a Postgres deadlock (40P01) anywhere in the chain.
func isDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

type ticketRow struct {
	Status string
	HoldID *uuid.UUID
}

func getTicket(t *testing.T, pool *pgxpool.Pool, eventID, seatID uuid.UUID) ticketRow {
	t.Helper()
	var r ticketRow
	err := pool.QueryRow(context.Background(),
		`SELECT status, hold_id FROM tickets WHERE event_id = $1 AND seat_id = $2`,
		eventID, seatID).Scan(&r.Status, &r.HoldID)
	if err != nil {
		t.Fatalf("get ticket %s: %v", seatID, err)
	}
	return r
}

func countRows(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count (%s): %v", sql, err)
	}
	return n
}

func mustCreate(t *testing.T, svc *hold.Service, in hold.CreateInput) hold.Hold {
	t.Helper()
	h, err := svc.Create(context.Background(), in)
	if err != nil {
		t.Fatalf("Create(%+v): %v", in, err)
	}
	return h
}

// ---------- 1. the headline test ----------

// 1,000 different users press "hold" on the same seat at the same moment.
// Exactly one must win; the other 999 must get a clean SEAT_TAKEN.
func TestCreate_OneThousandUsersOneSeat(t *testing.T) {
	const users = 1000
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)
	seat := seats[0]

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	type result struct {
		hold hold.Hold
		err  error
	}
	results := make([]result, users)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range users {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h, err := svc.Create(ctx, hold.CreateInput{
				UserID:         uuid.New(),
				EventID:        eventID,
				SeatIDs:        []uuid.UUID{seat},
				IdempotencyKey: newKey(),
			})
			results[i] = result{h, err}
		}()
	}

	began := time.Now()
	close(start)
	wg.Wait()
	elapsed := time.Since(began)
	t.Logf("%d concurrent Create calls on 1 seat took %v", users, elapsed)

	var winners []hold.Hold
	taken, other := 0, 0
	for _, r := range results {
		switch ste, ok := seatTaken(r.err); {
		case r.err == nil:
			winners = append(winners, r.hold)
		case ok:
			if len(ste.SeatIDs) != 1 || ste.SeatIDs[0] != seat {
				t.Errorf("SeatTakenError lists %v, want [%s]", ste.SeatIDs, seat)
			}
			taken++
		default:
			if other < 5 {
				t.Errorf("unexpected error: %v", r.err)
			}
			other++
		}
	}
	if len(winners) != 1 || taken != users-1 || other != 0 {
		t.Fatalf("got %d successes, %d SeatTakenError, %d other errors; want 1, %d, 0",
			len(winners), taken, other, users-1)
	}

	winner := winners[0]
	if !slices.Equal(winner.SeatIDs, []uuid.UUID{seat}) {
		t.Errorf("winner seats = %v, want [%s]", winner.SeatIDs, seat)
	}
	tk := getTicket(t, pool, eventID, seat)
	if tk.Status != "HELD" || tk.HoldID == nil || *tk.HoldID != winner.ID {
		t.Errorf("ticket = %s hold_id=%v, want HELD hold_id=%s", tk.Status, tk.HoldID, winner.ID)
	}
	if n := countRows(t, pool,
		`SELECT count(*) FROM seat_holds WHERE event_id = $1 AND status = 'ACTIVE'`, eventID); n != 1 {
		t.Errorf("%d ACTIVE seat_holds rows for the event, want 1", n)
	}
	// Losers roll back, so their seat_holds rows must not exist at all.
	if n := countRows(t, pool, `SELECT count(*) FROM seat_holds WHERE event_id = $1`, eventID); n != 1 {
		t.Errorf("%d seat_holds rows for the event, want 1 (losers must roll back)", n)
	}
}

// ---------- 2. overlapping multi-seat holds ----------

// Many users grab overlapping seat sets, passed in random order. If rows were locked in
// request order, A(1,2) and B(2,1) could deadlock. HoldTickets locks in seat_id order.
func TestCreate_OverlappingHoldsNoDeadlock(t *testing.T) {
	const (
		numSeats = 10
		users    = 200
	)
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, numSeats, 1000)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	type result struct {
		requested []uuid.UUID
		hold      hold.Hold
		err       error
	}
	results := make([]result, users)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range users {
		// 2 to 4 distinct seats, shuffled.
		perm := rand.Perm(numSeats)[:2+rand.IntN(3)]
		req := make([]uuid.UUID, len(perm))
		for j, p := range perm {
			req[j] = seats[p]
		}
		results[i].requested = req

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h, err := svc.Create(ctx, hold.CreateInput{
				UserID:         uuid.New(),
				EventID:        eventID,
				SeatIDs:        slices.Clone(req),
				IdempotencyKey: newKey(),
			})
			results[i].hold, results[i].err = h, err
		}()
	}
	close(start)
	wg.Wait()

	successes := map[uuid.UUID][]uuid.UUID{} // hold ID -> sorted seats
	owner := map[uuid.UUID]uuid.UUID{}       // seat -> hold ID, from the successful results
	for _, r := range results {
		if r.err != nil {
			if isDeadlock(r.err) {
				t.Errorf("deadlock (40P01): %v", r.err)
				continue
			}
			ste, ok := seatTaken(r.err)
			if !ok {
				t.Errorf("unexpected error: %v", r.err)
				continue
			}
			if len(ste.SeatIDs) == 0 {
				t.Errorf("SeatTakenError with no seats")
			}
			for _, s := range ste.SeatIDs {
				if !slices.Contains(r.requested, s) {
					t.Errorf("SeatTakenError lists seat %s that was not requested", s)
				}
			}
			continue
		}
		got := sorted(r.hold.SeatIDs)
		if !slices.Equal(got, sorted(r.requested)) {
			t.Errorf("hold %s seats = %v, requested %v", r.hold.ID, got, r.requested)
		}
		successes[r.hold.ID] = got
		for _, s := range got {
			if prev, dup := owner[s]; dup {
				t.Errorf("seat %s returned by two successful holds: %s and %s", s, prev, r.hold.ID)
			}
			owner[s] = r.hold.ID
		}
	}
	if len(successes) == 0 {
		t.Fatal("no hold succeeded")
	}
	t.Logf("%d of %d holds succeeded, %d of %d seats held", len(successes), users, len(owner), numSeats)

	// The database must agree exactly with the successful results.
	rows, err := pool.Query(context.Background(), `
		SELECT hold_id, array_agg(seat_id ORDER BY seat_id)
		FROM tickets WHERE event_id = $1 AND status = 'HELD'
		GROUP BY hold_id`, eventID)
	if err != nil {
		t.Fatal(err)
	}
	inDB := map[uuid.UUID][]uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		var ss []uuid.UUID
		if err := rows.Scan(&id, &ss); err != nil {
			t.Fatal(err)
		}
		inDB[id] = sorted(ss)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(inDB) != len(successes) {
		t.Errorf("%d holds own tickets in the DB, %d holds succeeded", len(inDB), len(successes))
	}
	for id, want := range successes {
		if got := inDB[id]; !slices.Equal(got, want) {
			t.Errorf("hold %s: DB has seats %v, Create returned %v", id, got, want)
		}
	}
	if n := countRows(t, pool,
		`SELECT count(*) FROM seat_holds WHERE event_id = $1 AND status = 'ACTIVE'`, eventID); n != len(successes) {
		t.Errorf("%d ACTIVE seat_holds rows, want %d", n, len(successes))
	}
}

// ---------- 3. all or nothing ----------

func TestCreate_AllOrNothing(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 3, 5000)
	s1, s2, s3 := seats[0], seats[1], seats[2]

	a := mustCreate(t, svc, hold.CreateInput{
		UserID: uuid.New(), EventID: eventID, SeatIDs: []uuid.UUID{s2}, IdempotencyKey: newKey(),
	})

	userB := uuid.New()
	_, err := svc.Create(context.Background(), hold.CreateInput{
		UserID: userB, EventID: eventID, SeatIDs: []uuid.UUID{s1, s2, s3}, IdempotencyKey: newKey(),
	})
	ste, ok := seatTaken(err)
	if !ok {
		t.Fatalf("err = %v, want SeatTakenError", err)
	}
	if !slices.Equal(ste.SeatIDs, []uuid.UUID{s2}) {
		t.Errorf("SeatTakenError lists %v, want [%s]", ste.SeatIDs, s2)
	}

	for _, s := range []uuid.UUID{s1, s3} {
		if tk := getTicket(t, pool, eventID, s); tk.Status != "AVAILABLE" || tk.HoldID != nil {
			t.Errorf("seat %s = %s hold_id=%v, want AVAILABLE with no hold", s, tk.Status, tk.HoldID)
		}
	}
	if tk := getTicket(t, pool, eventID, s2); tk.Status != "HELD" || tk.HoldID == nil || *tk.HoldID != a.ID {
		t.Errorf("seat 2 = %s hold_id=%v, want HELD by %s", tk.Status, tk.HoldID, a.ID)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM seat_holds WHERE user_id = $1`, userB); n != 0 {
		t.Errorf("%d seat_holds rows for user B, want 0", n)
	}
}

// ---------- 4. idempotent replay ----------

func TestCreate_IdempotentReplay(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)

	in := hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()}
	first := mustCreate(t, svc, in)
	second := mustCreate(t, svc, in)

	if second.ID != first.ID {
		t.Errorf("replay returned hold %s, want %s", second.ID, first.ID)
	}
	if second.TotalCents != first.TotalCents || second.Currency != first.Currency ||
		!second.ExpiresAt.Equal(first.ExpiresAt) || !slices.Equal(sorted(second.SeatIDs), sorted(first.SeatIDs)) {
		t.Errorf("replay = %+v, want %+v", second, first)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM seat_holds WHERE user_id = $1`, in.UserID); n != 1 {
		t.Errorf("%d seat_holds rows, want 1", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM outbox WHERE aggregate_id = $1`, first.ID); n != 1 {
		t.Errorf("%d outbox rows for the hold, want 1", n)
	}
}

// ---------- 5. key reused with a different body ----------

func TestCreate_IdempotencyKeyReused(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)

	user, key := uuid.New(), newKey()
	mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats[:1], IdempotencyKey: key})

	_, err := svc.Create(context.Background(), hold.CreateInput{
		UserID: user, EventID: eventID, SeatIDs: seats[1:], IdempotencyKey: key,
	})
	if !errors.Is(err, hold.ErrIdempotencyKeyReused) {
		t.Fatalf("err = %v, want ErrIdempotencyKeyReused", err)
	}
	if tk := getTicket(t, pool, eventID, seats[1]); tk.Status != "AVAILABLE" {
		t.Errorf("second seat = %s, want AVAILABLE", tk.Status)
	}
}

// ---------- 6. one active hold per user per event ----------

func TestCreate_ActiveHoldExists(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)

	user := uuid.New()
	mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats[:1], IdempotencyKey: newKey()})

	_, err := svc.Create(context.Background(), hold.CreateInput{
		UserID: user, EventID: eventID, SeatIDs: seats[1:], IdempotencyKey: newKey(),
	})
	if !errors.Is(err, hold.ErrActiveHoldExists) {
		t.Fatalf("err = %v, want ErrActiveHoldExists", err)
	}
	if tk := getTicket(t, pool, eventID, seats[1]); tk.Status != "AVAILABLE" {
		t.Errorf("second seat = %s, want AVAILABLE", tk.Status)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM seat_holds WHERE user_id = $1`, user); n != 1 {
		t.Errorf("%d seat_holds rows for the user, want 1", n)
	}
}

// ---------- 7. an expired hold frees its seats ----------

func TestCreate_ExpiredHoldCanBeTakenOver(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)
	seat := seats[0]

	a := mustCreate(t, svc, hold.CreateInput{
		UserID: uuid.New(), EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey(),
	})

	// Simulate "12 minutes later, before the sweeper has run": the hold's time and its
	// 2-minute grace period are over, but A's seat_holds row is still ACTIVE and the ticket
	// is still HELD. This is the realistic state the design relies on ("correctness never
	// waits for the sweeper"), and the harder case for Create. We deliberately do NOT mark
	// A's row EXPIRED: B is a different user, so A's ACTIVE row can't block B through the
	// one-active-hold-per-user index either way; what matters is that HoldTickets treats
	// HELD + held_until < now() as free.
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`UPDATE tickets SET held_until = now() - interval '1 second' WHERE hold_id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE seat_holds SET expires_at = now() - interval '2 minutes 1 second' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}

	b := mustCreate(t, svc, hold.CreateInput{
		UserID: uuid.New(), EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey(),
	})
	if b.ID == a.ID {
		t.Fatal("B got A's hold back")
	}
	tk := getTicket(t, pool, eventID, seat)
	if tk.Status != "HELD" || tk.HoldID == nil || *tk.HoldID != b.ID {
		t.Errorf("ticket = %s hold_id=%v, want HELD by B (%s)", tk.Status, tk.HoldID, b.ID)
	}
	var heldUntil time.Time
	if err := pool.QueryRow(ctx, `SELECT held_until FROM tickets WHERE event_id = $1 AND seat_id = $2`,
		eventID, seat).Scan(&heldUntil); err != nil {
		t.Fatal(err)
	}
	if !heldUntil.After(time.Now().Add(11 * time.Minute)) {
		t.Errorf("held_until = %v, want about now + 12 minutes", heldUntil)
	}
}

// ---------- 8. invalid seat lists ----------

func TestCreate_InvalidSeats(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, hold.MaxSeatsPerHold+1, 5000)
	_, otherEventSeats := testdb.SeedEvent(t, pool, 1, 5000)

	cases := []struct {
		name  string
		seats []uuid.UUID
	}{
		{"no seats", nil},
		{"too many seats", seats[:hold.MaxSeatsPerHold+1]},
		{"duplicate seat", []uuid.UUID{seats[0], seats[1], seats[0]}},
		{"unknown seat", []uuid.UUID{seats[0], uuid.New()}},
		{"seat from another event", []uuid.UUID{seats[0], otherEventSeats[0]}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			user := uuid.New()
			_, err := svc.Create(context.Background(), hold.CreateInput{
				UserID: user, EventID: eventID, SeatIDs: tc.seats, IdempotencyKey: newKey(),
			})
			if !errors.Is(err, hold.ErrInvalidSeats) {
				t.Fatalf("err = %v, want ErrInvalidSeats", err)
			}
			if n := countRows(t, pool, `SELECT count(*) FROM seat_holds WHERE user_id = $1`, user); n != 0 {
				t.Errorf("%d seat_holds rows left behind, want 0", n)
			}
		})
	}
	if n := countRows(t, pool,
		`SELECT count(*) FROM tickets WHERE event_id = $1 AND status <> 'AVAILABLE'`, eventID); n != 0 {
		t.Errorf("%d tickets not AVAILABLE after invalid requests, want 0", n)
	}
}

// ---------- 9. totals come from the database ----------

func TestCreate_Totals(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, vip := testdb.SeedEvent(t, pool, 1, 10000)
	// A second seat in the same event at a different price.
	cheap := uuid.New()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO tickets (event_id, seat_id, price_cents, currency) VALUES ($1, $2, 5000, 'USD')`,
		eventID, cheap); err != nil {
		t.Fatal(err)
	}

	before := time.Now()
	h := mustCreate(t, svc, hold.CreateInput{
		UserID: uuid.New(), EventID: eventID, SeatIDs: []uuid.UUID{cheap, vip[0]}, IdempotencyKey: newKey(),
	})

	if h.TotalCents != 15000 {
		t.Errorf("TotalCents = %d, want 15000", h.TotalCents)
	}
	if h.Currency != "USD" {
		t.Errorf("Currency = %q, want USD", h.Currency)
	}
	if h.EventID != eventID {
		t.Errorf("EventID = %s, want %s", h.EventID, eventID)
	}
	if !slices.Equal(sorted(h.SeatIDs), sorted([]uuid.UUID{cheap, vip[0]})) {
		t.Errorf("SeatIDs = %v", h.SeatIDs)
	}
	want := before.Add(10 * time.Minute)
	if d := h.ExpiresAt.Sub(want); d < -time.Minute || d > time.Minute {
		t.Errorf("ExpiresAt = %v, want about %v (off by %v)", h.ExpiresAt, want, d)
	}
}


// ---------- 10. the user's own expired hold, before the sweeper has run ----------

// expireHold backdates a hold to "its 10 minutes just ended": expires_at has passed, but
// held_until (expires_at + 2 minutes grace) has not, and the row is still ACTIVE because the
// sweeper hasn't run. Without the fix, this user's next hold fails with ACTIVE_HOLD_EXISTS.
func expireHold(t *testing.T, pool *pgxpool.Pool, holdID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE seat_holds SET expires_at = now() - interval '1 second' WHERE id = $1`, holdID); err != nil {
		t.Fatal(err)
	}
}

func holdStatus(t *testing.T, pool *pgxpool.Pool, holdID uuid.UUID) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(),
		`SELECT status FROM seat_holds WHERE id = $1`, holdID).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func holdExpiredEvents(t *testing.T, pool *pgxpool.Pool, holdID uuid.UUID) int {
	t.Helper()
	return countRows(t, pool,
		`SELECT count(*) FROM outbox WHERE aggregate_id = $1 AND event_type = 'HoldExpired'`, holdID)
}

func TestCreate_OwnExpiredHoldSameSeats(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	user := uuid.New()

	old := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})
	expireHold(t, pool, old.ID)

	// The seats are still HELD by the old hold (grace period), but they are the user's own.
	h := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})
	if h.ID == old.ID {
		t.Fatal("got the old hold back")
	}
	if s := holdStatus(t, pool, old.ID); s != "EXPIRED" {
		t.Errorf("old hold = %s, want EXPIRED", s)
	}
	for _, s := range seats {
		if tk := getTicket(t, pool, eventID, s); tk.Status != "HELD" || tk.HoldID == nil || *tk.HoldID != h.ID {
			t.Errorf("seat %s = %s hold_id=%v, want HELD by the new hold %s", s, tk.Status, tk.HoldID, h.ID)
		}
	}
	if n := holdExpiredEvents(t, pool, old.ID); n != 1 {
		t.Errorf("%d HoldExpired outbox rows for the old hold, want 1", n)
	}
}

func TestCreate_OwnExpiredHoldOtherSeats(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	user := uuid.New()

	old := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats[:1], IdempotencyKey: newKey()})
	expireHold(t, pool, old.ID)

	mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats[1:], IdempotencyKey: newKey()})
	if tk := getTicket(t, pool, eventID, seats[0]); tk.Status != "AVAILABLE" || tk.HoldID != nil {
		t.Errorf("old seat = %s hold_id=%v, want AVAILABLE with no hold", tk.Status, tk.HoldID)
	}
	if s := holdStatus(t, pool, old.ID); s != "EXPIRED" {
		t.Errorf("old hold = %s, want EXPIRED", s)
	}
}

func TestCreate_OwnExpiredHoldKeptWhenNewHoldFails(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	user := uuid.New()

	old := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats[:1], IdempotencyKey: newKey()})
	mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats[1:], IdempotencyKey: newKey()})
	expireHold(t, pool, old.ID)

	// The new hold asks for a seat someone else holds, so the whole transaction rolls back,
	// including the expiry of the old hold: the sweeper will still handle it.
	_, err := svc.Create(context.Background(), hold.CreateInput{
		UserID: user, EventID: eventID, SeatIDs: seats[1:], IdempotencyKey: newKey(),
	})
	if _, ok := seatTaken(err); !ok {
		t.Fatalf("err = %v, want SeatTakenError", err)
	}
	if s := holdStatus(t, pool, old.ID); s != "ACTIVE" {
		t.Errorf("old hold = %s, want ACTIVE (rolled back)", s)
	}
	if tk := getTicket(t, pool, eventID, seats[0]); tk.Status != "HELD" || tk.HoldID == nil || *tk.HoldID != old.ID {
		t.Errorf("old seat = %s hold_id=%v, want still HELD by %s", tk.Status, tk.HoldID, old.ID)
	}
	if n := holdExpiredEvents(t, pool, old.ID); n != 0 {
		t.Errorf("%d HoldExpired outbox rows, want 0", n)
	}
}
