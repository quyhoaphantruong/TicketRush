package testdb_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

func TestSeed(t *testing.T) {
	pool := testdb.Pool(t)
	venueID, seatIDs := testdb.SeedVenue(t, pool, 3, 4)
	if len(seatIDs) != 12 {
		t.Fatalf("got %d seat IDs, want 12", len(seatIDs))
	}
	eventID := testdb.SeedEvent(t, pool, venueID, "Test", time.Now().Add(time.Hour), "ACTIVE")

	var seats, events int
	err := pool.QueryRow(context.Background(), `
		SELECT (SELECT count(*) FROM seats WHERE venue_id = $1),
		       (SELECT count(*) FROM events WHERE id = $2 AND venue_id = $1)`, venueID, eventID).Scan(&seats, &events)
	if err != nil {
		t.Fatal(err)
	}
	if seats != 12 || events != 1 {
		t.Fatalf("seats=%d events=%d, want 12, 1", seats, events)
	}
	if got := pool.Config().MaxConns; got != 20 {
		t.Fatalf("pool MaxConns = %d, want 20", got)
	}
}

func TestSchemaRejectsDuplicateSeat(t *testing.T) {
	pool := testdb.Pool(t)
	venueID, _ := testdb.SeedVenue(t, pool, 1, 1)
	_, err := pool.Exec(context.Background(),
		`INSERT INTO seats (venue_id, row_label, seat_number) VALUES ($1, 'A', 1)`, venueID)
	if err == nil {
		t.Fatal("inserted a second seat A1 in the same venue")
	}
}
