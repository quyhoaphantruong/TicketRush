// Package testdb gives integration tests a real PostgreSQL: the one from docker compose.
//
// Start Postgres first, from the repo root:
//
//	docker compose up -d postgres
//
// Each test binary (package) creates its own throwaway database, applies the
// migrations, and drops it when done, so the dev "catalog" database is never touched.
// Set TEST_DATABASE_URL to use another server; it must point at a database the user
// can connect to (e.g. "postgres") and the user needs CREATEDB.
//
// Use it from TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }
//
// Tests seed their own venues and events with SeedVenue and SeedEvent. Tests that
// list all events call Reset first, since other tests' events would show up too.
package testdb

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/db"
)

// defaultAdminURL matches the dev-only credentials in docker-compose.yml.
const defaultAdminURL = "postgres://ticketrush:ticketrush@localhost:5432/postgres?sslmode=disable"

var (
	pool *pgxpool.Pool
	dsn  string
)

// Start creates the test database, applies the migrations, runs the tests and drops the database.
// It returns the exit code for os.Exit.
func Start(m *testing.M) int {
	stop, err := start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "testdb:", err)
		return 1
	}
	code := m.Run()
	if err := stop(); err != nil {
		fmt.Fprintln(os.Stderr, "testdb: stop:", err)
	}
	return code
}

func start() (stop func() error, err error) {
	ctx := context.Background()
	adminURL := os.Getenv("TEST_DATABASE_URL")
	if adminURL == "" {
		adminURL = defaultAdminURL
	}
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return nil, fmt.Errorf("connect to %s (is `docker compose up -d postgres` running?): %w", redact(adminURL), err)
	}

	// One database per test binary: `go test ./...` runs packages in parallel.
	name := fmt.Sprintf("catalog_test_%d", os.Getpid())
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); err != nil {
		admin.Close(ctx)
		return nil, fmt.Errorf("drop old test database: %w", err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		admin.Close(ctx)
		return nil, fmt.Errorf("create test database: %w", err)
	}
	stop = func() error {
		if pool != nil {
			pool.Close()
		}
		_, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
		admin.Close(context.Background())
		return err
	}

	cfg, err := pgx.ParseConfig(adminURL)
	if err != nil {
		stop()
		return nil, err
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(cfg.User, cfg.Password),
		Host:     net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))),
		Path:     "/" + name,
		RawQuery: "sslmode=disable",
	}
	dsn = u.String()
	if err := migrateUp(dsn); err != nil {
		stop()
		return nil, err
	}

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		stop()
		return nil, err
	}
	// Small: other services' tests share the same Postgres, and these tests don't hammer it.
	poolCfg.MaxConns = 20
	pool, err = pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		stop()
		return nil, err
	}
	return stop, nil
}

// redact hides the password in a connection string for error messages.
func redact(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "TEST_DATABASE_URL"
	}
	return u.Redacted()
}

func migrateUp(dsn string) error {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		return errors.New("runtime.Caller failed")
	}
	// internal/testdb/testdb.go -> <service>/db/migrations
	dir := filepath.Join(filepath.Dir(thisFile), "..", "..", "db", "migrations")
	// iofs over os.DirFS avoids the file:// source's trouble with Windows drive letters.
	src, err := iofs.New(os.DirFS(dir), ".")
	if err != nil {
		return fmt.Errorf("migrations source %s: %w", dir, err)
	}
	mg, err := migrate.NewWithSourceInstance("iofs", src, "pgx5"+dsn[len("postgres"):])
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	defer mg.Close()
	if err := mg.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrate up: %w", err)
	}
	return nil
}

// Pool returns the shared pool (MaxConns 20). Don't close it.
func Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	if pool == nil {
		t.Fatal("testdb: no test database; call testdb.Start from TestMain")
	}
	return pool
}

// DSN returns the connection string of the test database.
func DSN(t testing.TB) string {
	t.Helper()
	if dsn == "" {
		t.Fatal("testdb: no test database; call testdb.Start from TestMain")
	}
	return dsn
}

// SeedVenue creates a venue with rows × perRow seats (rows A, B, ...; seats 1..perRow),
// inserted in a shuffled order so tests can check the layout is sorted by the query.
// It returns the venue ID and the seat IDs in layout order (row, then number).
func SeedVenue(t testing.TB, p *pgxpool.Pool, rows, perRow int) (venueID uuid.UUID, seatIDs []uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	q := db.New(p)
	v, err := q.CreateVenue(ctx, db.CreateVenueParams{Name: "Venue " + uuid.NewString()[:8], Address: "1 Test St", City: "Testville"})
	if err != nil {
		t.Fatalf("seed venue: %v", err)
	}
	params := make([]db.CreateSeatsParams, 0, rows*perRow)
	for r := range rows {
		for n := 1; n <= perRow; n++ {
			params = append(params, db.CreateSeatsParams{
				VenueID: v.ID, RowLabel: string(rune('A' + r)), SeatNumber: int32(n), SeatType: "STANDARD",
			})
		}
	}
	rand.Shuffle(len(params), func(i, j int) { params[i], params[j] = params[j], params[i] })
	if _, err := q.CreateSeats(ctx, params); err != nil {
		t.Fatalf("seed seats: %v", err)
	}
	seats, err := q.ListVenueSeats(ctx, v.ID)
	if err != nil {
		t.Fatalf("seed seats: %v", err)
	}
	for _, s := range seats {
		seatIDs = append(seatIDs, s.ID)
	}
	return v.ID, seatIDs
}

// SeedEvent creates an event at the venue. Sales open a day before it starts.
func SeedEvent(t testing.TB, p *pgxpool.Pool, venueID uuid.UUID, name string, startsAt time.Time, status string) uuid.UUID {
	t.Helper()
	ev, err := db.New(p).CreateEvent(context.Background(), db.CreateEventParams{
		VenueID: venueID, Name: name, StartsAt: startsAt, SalesOpenAt: startsAt.Add(-24 * time.Hour), Status: status,
	})
	if err != nil {
		t.Fatalf("seed event: %v", err)
	}
	return ev.ID
}

// Reset empties all tables.
func Reset(t testing.TB, p *pgxpool.Pool) {
	t.Helper()
	if _, err := p.Exec(context.Background(), "TRUNCATE events, seats, venues"); err != nil {
		t.Fatalf("reset: %v", err)
	}
}
