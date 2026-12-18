// Package testdb runs a real PostgreSQL 16 for integration tests, without Docker.
//
// Use it from TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }
//
// One Postgres runs per test binary (per package). Each test seeds its own event
// with SeedEvent, so tests can share the database without interfering.
package testdb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/db"
)

const (
	user     = "postgres"
	password = "postgres"
	database = "inventory"
)

var (
	pool *pgxpool.Pool
	dsn  string
)

// Start starts Postgres, applies the migrations, runs the tests and stops Postgres.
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
	port, err := freePort()
	if err != nil {
		return nil, fmt.Errorf("free port: %w", err)
	}
	runtimeDir, err := os.MkdirTemp("", "ticketrush-inventory-pg-")
	if err != nil {
		return nil, err
	}

	var logs bytes.Buffer
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V16).
		Port(uint32(port)).
		Username(user).
		Password(password).
		Database(database).
		RuntimePath(runtimeDir).
		DataPath(filepath.Join(runtimeDir, "data")).
		StartTimeout(2 * time.Minute).
		StartParameters(map[string]string{
			"max_connections": "200",
			// Throwaway data: durability only slows the tests down.
			"fsync":              "off",
			"synchronous_commit": "off",
			"full_page_writes":   "off",
		}).
		Logger(&logs))
	if err := pg.Start(); err != nil {
		os.RemoveAll(runtimeDir)
		return nil, fmt.Errorf("start postgres: %w\n%s", err, logs.String())
	}
	stop = func() error {
		if pool != nil {
			pool.Close()
		}
		err := pg.Stop()
		os.RemoveAll(runtimeDir)
		return err
	}

	dsn = fmt.Sprintf("postgres://%s:%s@localhost:%d/%s?sslmode=disable", user, password, port, database)
	if err := migrateUp(dsn); err != nil {
		stop()
		return nil, err
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		stop()
		return nil, err
	}
	cfg.MaxConns = 50
	pool, err = pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		stop()
		return nil, err
	}
	return stop, nil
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

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// Pool returns the shared pool (MaxConns 50). Don't close it.
func Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	if pool == nil {
		t.Fatal("testdb: Postgres is not running; call testdb.Start from TestMain")
	}
	return pool
}

// DSN returns the connection string of the test database.
func DSN(t testing.TB) string {
	t.Helper()
	if dsn == "" {
		t.Fatal("testdb: Postgres is not running; call testdb.Start from TestMain")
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
