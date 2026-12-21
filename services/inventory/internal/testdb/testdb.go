// Package testdb gives integration tests a real PostgreSQL: the one from docker compose.
//
// Start Postgres first, from the repo root:
//
//	docker compose up -d postgres
//
// Each test binary (package) creates its own throwaway database, applies the
// migrations, and drops it when done, so the dev "inventory" database is never touched.
// Set TEST_DATABASE_URL to use another server; it must point at a database the user
// can connect to (e.g. "postgres") and the user needs CREATEDB.
//
// Use it from TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }
//
// Each test seeds its own event with SeedEvent, so tests can share the database without interfering.
package testdb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/db"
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
	name := fmt.Sprintf("inventory_test_%d", os.Getpid())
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
	poolCfg.MaxConns = 50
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

// Pool returns the shared pool (MaxConns 50). Don't close it.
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

// SeedEvent creates tickets for a new random event: seats AVAILABLE, all with the
// same price, in USD. The returned seat IDs are sorted.
func SeedEvent(t testing.TB, p *pgxpool.Pool, seats int, priceCents int64) (eventID uuid.UUID, seatIDs []uuid.UUID) {
	t.Helper()
	eventID = uuid.New()
	seatIDs = make([]uuid.UUID, seats)
	rows := make([]db.CreateTicketsParams, seats)
	for i := range seatIDs {
		seatIDs[i] = uuid.New()
	}
	slices.SortFunc(seatIDs, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	for i, id := range seatIDs {
		rows[i] = db.CreateTicketsParams{EventID: eventID, SeatID: id, PriceCents: priceCents, Currency: "USD"}
	}
	n, err := db.New(p).CreateTickets(context.Background(), rows)
	if err != nil {
		t.Fatalf("seed event: %v", err)
	}
	if int(n) != seats {
		t.Fatalf("seed event: inserted %d tickets, want %d", n, seats)
	}
	return eventID, seatIDs
}
