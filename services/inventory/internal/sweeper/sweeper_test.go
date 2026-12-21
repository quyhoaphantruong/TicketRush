package sweeper_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/sweeper"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

var discard = slog.New(slog.DiscardHandler)

// ---------- helpers ----------

// holdSeats creates a hold on seats for a new user.
func holdSeats(t *testing.T, svc *hold.Service, eventID uuid.UUID, seats ...uuid.UUID) hold.Hold {
	t.Helper()
	h, err := svc.Create(context.Background(), hold.CreateInput{
		UserID: uuid.New(), EventID: eventID, SeatIDs: seats, IdempotencyKey: uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("create hold: %v", err)
	}
	return h
}

// backdate moves a hold's expiry ago into the past, and its tickets' held_until with it
// (held_until is always expires_at + 2 minutes).
func backdate(t *testing.T, pool *pgxpool.Pool, holdID uuid.UUID, ago time.Duration) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`UPDATE seat_holds SET expires_at = now() - make_interval(secs => $2) WHERE id = $1`,
		holdID, ago.Seconds()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE tickets SET held_until = now() - make_interval(secs => $2) + interval '2 minutes'
		 WHERE hold_id = $1 AND status = 'HELD'`,
		holdID, ago.Seconds()); err != nil {
		t.Fatal(err)
	}
}

// pastGrace is far enough back for ClaimExpiredHolds (expires_at < now() - 2 minutes).
const pastGrace = 2*time.Minute + time.Second

func countRows(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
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

// ticket returns a seat's status and the hold it points at (uuid.Nil if none).
func ticket(t *testing.T, pool *pgxpool.Pool, eventID, seatID uuid.UUID) (string, uuid.UUID) {
	t.Helper()
	var status string
	var holdID uuid.NullUUID
	if err := pool.QueryRow(context.Background(),
		`SELECT status, hold_id FROM tickets WHERE event_id = $1 AND seat_id = $2`,
		eventID, seatID).Scan(&status, &holdID); err != nil {
		t.Fatal(err)
	}
	return status, holdID.UUID
}

func sweep(t *testing.T, s *sweeper.Sweeper) int {
	t.Helper()
	n, err := s.Sweep(context.Background())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return n
}

// ---------- against the database ----------

func TestSweep_ExpiresHoldsPastGrace(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 5, 5000)

	// 5 holds with a batch size of 2: three batches, the last one short.
	var holds []hold.Hold
	for _, seat := range seats {
		h := holdSeats(t, svc, eventID, seat)
		backdate(t, pool, h.ID, pastGrace)
		holds = append(holds, h)
	}

	s := sweeper.New(svc, sweeper.Config{BatchSize: 2}, discard)
	if n := sweep(t, s); n != len(holds) {
		t.Errorf("swept %d holds, want %d", n, len(holds))
	}
	for i, h := range holds {
		if st := holdStatus(t, pool, h.ID); st != hold.StatusExpired {
			t.Errorf("hold %d status = %s, want EXPIRED", i, st)
		}
		if st, owner := ticket(t, pool, eventID, seats[i]); st != "AVAILABLE" || owner != uuid.Nil {
			t.Errorf("seat %d = %s hold %s, want AVAILABLE with no hold", i, st, owner)
		}
		if n := holdExpiredEvents(t, pool, h.ID); n != 1 {
			t.Errorf("hold %d has %d HoldExpired events, want 1", i, n)
		}
	}

	// Nothing left: a second sweep does nothing and sends nothing.
	if n := sweep(t, s); n != 0 {
		t.Errorf("second sweep expired %d holds, want 0", n)
	}
	for _, h := range holds {
		if n := holdExpiredEvents(t, pool, h.ID); n != 1 {
			t.Errorf("after second sweep: %d HoldExpired events, want 1", n)
		}
	}
}

func TestSweep_LeavesHoldsInGrace(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)

	fresh := holdSeats(t, svc, eventID, seats[0])
	inGrace := holdSeats(t, svc, eventID, seats[1])
	// Expired a minute ago: a late payment may still confirm it, so it must stay.
	backdate(t, pool, inGrace.ID, time.Minute)

	sweep(t, sweeper.New(svc, sweeper.Config{}, discard))

	for i, h := range []hold.Hold{fresh, inGrace} {
		if st := holdStatus(t, pool, h.ID); st != hold.StatusActive {
			t.Errorf("hold %d status = %s, want ACTIVE", i, st)
		}
		if st, owner := ticket(t, pool, eventID, seats[i]); st != "HELD" || owner != h.ID {
			t.Errorf("seat %d = %s hold %s, want HELD by %s", i, st, owner, h.ID)
		}
		if n := holdExpiredEvents(t, pool, h.ID); n != 0 {
			t.Errorf("hold %d has %d HoldExpired events, want 0", i, n)
		}
	}
}

func TestSweep_LeavesConfirmedHolds(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)

	h := holdSeats(t, svc, eventID, seats[0])
	if err := svc.Confirm(context.Background(), h.ID, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE seat_holds SET expires_at = now() - interval '1 hour' WHERE id = $1`, h.ID); err != nil {
		t.Fatal(err)
	}

	sweep(t, sweeper.New(svc, sweeper.Config{}, discard))

	if st := holdStatus(t, pool, h.ID); st != hold.StatusConfirmed {
		t.Errorf("status = %s, want CONFIRMED", st)
	}
	if st, _ := ticket(t, pool, eventID, seats[0]); st != "BOOKED" {
		t.Errorf("seat = %s, want BOOKED", st)
	}
	if n := holdExpiredEvents(t, pool, h.ID); n != 0 {
		t.Errorf("%d HoldExpired events, want 0", n)
	}
}

func TestSweep_DoesNotFreeSeatTakenOver(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)

	// A's time is fully over, so B may take the seat before the sweeper gets to A.
	a := holdSeats(t, svc, eventID, seats[0])
	backdate(t, pool, a.ID, pastGrace)
	b := holdSeats(t, svc, eventID, seats[0])

	sweep(t, sweeper.New(svc, sweeper.Config{}, discard))

	if st := holdStatus(t, pool, a.ID); st != hold.StatusExpired {
		t.Errorf("A status = %s, want EXPIRED", st)
	}
	if n := holdExpiredEvents(t, pool, a.ID); n != 1 {
		t.Errorf("A has %d HoldExpired events, want 1", n)
	}
	if st := holdStatus(t, pool, b.ID); st != hold.StatusActive {
		t.Errorf("B status = %s, want ACTIVE", st)
	}
	if st, owner := ticket(t, pool, eventID, seats[0]); st != "HELD" || owner != b.ID {
		t.Errorf("seat = %s hold %s, want still HELD by B (%s)", st, owner, b.ID)
	}
}

func TestSweep_ConcurrentSweepersNeverShareAHold(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	const holds = 60
	eventID, seats := testdb.SeedEvent(t, pool, holds, 5000)

	ids := make([]uuid.UUID, holds)
	for i, seat := range seats {
		h := holdSeats(t, svc, eventID, seat)
		ids[i] = h.ID
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE seat_holds SET expires_at = now() - interval '3 minutes' WHERE id = ANY($1)`, ids); err != nil {
		t.Fatal(err)
	}

	// Several "pods", small batches, all starting together, so their claims overlap.
	const pods = 4
	var (
		wg     sync.WaitGroup
		start  = make(chan struct{})
		total  atomic.Int64
		errsMu sync.Mutex
		errs   []error
	)
	for range pods {
		s := sweeper.New(svc, sweeper.Config{BatchSize: 3}, discard)
		wg.Go(func() {
			<-start
			n, err := s.Sweep(context.Background())
			total.Add(int64(n))
			if err != nil {
				errsMu.Lock()
				errs = append(errs, err)
				errsMu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("sweep errors: %v", errs)
	}
	// A sweeper stops at a short batch, which can happen while others still hold rows
	// locked. One more pass picks up anything left.
	total.Add(int64(sweep(t, sweeper.New(svc, sweeper.Config{}, discard))))

	if total.Load() != holds {
		t.Errorf("sweepers reported %d expired holds, want %d", total.Load(), holds)
	}
	if n := countRows(t, pool,
		`SELECT count(*) FROM outbox WHERE event_type = 'HoldExpired' AND aggregate_id = ANY($1)`, ids); n != holds {
		t.Errorf("%d HoldExpired events, want %d (one per hold)", n, holds)
	}
	if n := countRows(t, pool,
		`SELECT count(*) FROM (SELECT aggregate_id FROM outbox WHERE event_type = 'HoldExpired'
		   AND aggregate_id = ANY($1) GROUP BY aggregate_id HAVING count(*) > 1) dup`, ids); n != 0 {
		t.Errorf("%d holds got more than one HoldExpired", n)
	}
	if n := countRows(t, pool,
		`SELECT count(*) FROM tickets WHERE event_id = $1 AND status <> 'AVAILABLE'`, eventID); n != 0 {
		t.Errorf("%d seats not AVAILABLE, want 0", n)
	}
}

// ---------- the loop, with a fake Expirer ----------

// fakeExpirer returns the queued results in order, then 0.
type fakeExpirer struct {
	mu      sync.Mutex
	results []result
	calls   int
	called  chan struct{}
}

type result struct {
	n   int
	err error
}

func (f *fakeExpirer) ExpireBatch(_ context.Context, _ int) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	r := result{}
	if len(f.results) > 0 {
		r, f.results = f.results[0], f.results[1:]
	}
	select {
	case f.called <- struct{}{}:
	default:
	}
	return r.n, r.err
}

func TestSweep_LoopsUntilShortBatch(t *testing.T) {
	f := &fakeExpirer{results: []result{{n: 2}, {n: 2}, {n: 1}, {n: 2}}}
	n, err := sweeper.New(f, sweeper.Config{BatchSize: 2}, discard).Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 || f.calls != 3 {
		t.Errorf("expired %d in %d batches, want 5 in 3", n, f.calls)
	}
}

func TestRun_SurvivesErrorsAndStopsOnCancel(t *testing.T) {
	f := &fakeExpirer{
		results: []result{{err: errors.New("db down")}, {n: 1}},
		called:  make(chan struct{}, 10),
	}
	s := sweeper.New(f, sweeper.Config{Interval: 10 * time.Millisecond}, discard)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Run(ctx)
		close(done)
	}()

	// The first call fails; the loop must keep going and call again on later ticks.
	for range 3 {
		select {
		case <-f.called:
		case <-time.After(2 * time.Second):
			t.Fatal("sweeper stopped calling ExpireBatch after an error")
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after the context was cancelled")
	}
}
