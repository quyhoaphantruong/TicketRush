// Command chaos is the Phase 2 exit test: buy tickets while services are killed and
// restarted, then prove the system settled without breaking an invariant.
//
//	chaos run   [flags]   # drive purchases against `docker compose --profile app`, kill services meanwhile
//	chaos check [flags]   # read the service databases and check the invariants (runs on its own too)
//
// See README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	exitOK        = 0
	exitViolation = 1
	exitError     = 2
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(exitError)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var code int
	switch os.Args[1] {
	case "run":
		code = runCmd(ctx, os.Args[2:])
	case "check":
		code = checkCmd(ctx, os.Args[2:])
	default:
		usage()
		code = exitError
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: chaos run|check [flags]   (chaos <cmd> -h for the flags)")
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func checkCmd(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	bookingDB := fs.String("booking-db", env("BOOKING_DB_URL", "postgres://ticketrush:ticketrush@localhost:5432/booking?sslmode=disable"), "booking database URL (env BOOKING_DB_URL)")
	inventoryDB := fs.String("inventory-db", env("INVENTORY_DB_URL", "postgres://ticketrush:ticketrush@localhost:5432/inventory?sslmode=disable"), "inventory database URL (env INVENTORY_DB_URL)")
	paymentDB := fs.String("payment-db", env("PAYMENT_DB_URL", "postgres://ticketrush:ticketrush@localhost:5432/payment?sslmode=disable"), "payment database URL, only its outbox is checked; skipped if the database does not exist; empty to skip (env PAYMENT_DB_URL)")
	event := fs.String("event", "", "only check bookings, tickets and holds of this event ID (default: all)")
	outboxAge := fs.Duration("outbox-max-age", time.Minute, "an unpublished outbox row older than this is a violation")
	holdGrace := fs.Duration("hold-grace", 3*time.Minute, "an ACTIVE hold this long past expires_at is a violation (sweeper: 2m grace + interval)")
	expectFile := fs.String("expect", "", "expectations file written by `chaos run` (optional)")
	wait := fs.Duration("wait", 0, "keep re-checking until every invariant holds or this much time has passed (0: check once)")
	interval := fs.Duration("interval", 10*time.Second, "time between checks with -wait")
	maxPerRule := fs.Int("max-per-rule", 20, "show at most this many violations per rule (0: all)")
	_ = fs.Parse(args)

	opt := CheckOptions{OutboxMaxAge: *outboxAge, HoldGrace: *holdGrace}
	if *event != "" {
		id, err := uuid.Parse(*event)
		if err != nil {
			fmt.Fprintf(os.Stderr, "-event: %v\n", err)
			return exitError
		}
		opt.EventID = id
	}
	if *expectFile != "" {
		exps, err := readExpectations(*expectFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "-expect: %v\n", err)
			return exitError
		}
		opt.Expectations = exps
	}

	var dbs DBs
	for _, c := range []struct {
		name, url string
		dst       *Querier
		optional  bool
	}{
		{"booking", *bookingDB, &dbs.Booking, false},
		{"inventory", *inventoryDB, &dbs.Inventory, false},
		{"payment", *paymentDB, &dbs.Payment, true},
	} {
		if c.url == "" {
			continue
		}
		conn, err := pgx.Connect(ctx, c.url)
		if err != nil {
			var pgErr *pgconn.PgError
			if c.optional && errors.As(err, &pgErr) && pgErr.Code == "3D000" { // invalid_catalog_name
				fmt.Fprintf(os.Stderr, "note: no %s database, skipping its outbox\n", c.name)
				continue
			}
			fmt.Fprintf(os.Stderr, "connect to %s db: %v\n", c.name, err)
			return exitError
		}
		defer conn.Close(context.Background())
		*c.dst = conn
	}

	deadline := time.Now().Add(*wait)
	for {
		vs, sum, err := Check(ctx, dbs, opt)
		if err != nil {
			fmt.Fprintf(os.Stderr, "check: %v\n", err)
			return exitError
		}
		if len(vs) == 0 || *wait == 0 || time.Now().After(deadline) {
			PrintReport(os.Stdout, vs, sum, *maxPerRule)
			if len(vs) > 0 {
				return exitViolation
			}
			return exitOK
		}
		fmt.Printf("%s not settled yet (%s left): %s\n", time.Now().Format("15:04:05"),
			time.Until(deadline).Round(time.Second), countByRule(vs))
		select {
		case <-ctx.Done():
			PrintReport(os.Stdout, vs, sum, *maxPerRule)
			return exitViolation
		case <-time.After(*interval):
		}
	}
}

// Expectation is something the driver saw that must still be true after the system settled.
// One JSON object per line in the expectations file.
type Expectation struct {
	BookingID    uuid.UUID `json:"booking_id"`
	EventID      uuid.UUID `json:"event_id"`
	Why          string    `json:"why"`
	AllowedFinal []string  `json:"allowed_final"`
}

func readExpectations(path string) ([]Expectation, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Expectation
	for i, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e Expectation
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		out = append(out, e)
	}
	return out, nil
}
