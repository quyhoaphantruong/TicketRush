package testdb_test

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

func TestSeedEvent(t *testing.T) {
	pool := testdb.Pool(t)
	eventID, seatIDs := testdb.SeedEvent(t, pool, 25, 5000)

	if len(seatIDs) != 25 {
		t.Fatalf("got %d seat IDs, want 25", len(seatIDs))
	}
	for i := 1; i < len(seatIDs); i++ {
		if bytes.Compare(seatIDs[i-1][:], seatIDs[i][:]) >= 0 {
			t.Fatalf("seat IDs are not sorted at %d", i)
		}
	}

	var count, available int
	var sum int64
	err := pool.QueryRow(context.Background(), `
		SELECT count(*), count(*) FILTER (WHERE status = 'AVAILABLE' AND currency = 'USD'), sum(price_cents)
		FROM tickets WHERE event_id = $1`, eventID).Scan(&count, &available, &sum)
	if err != nil {
		t.Fatal(err)
	}
	if count != 25 || available != 25 || sum != 25*5000 {
		t.Fatalf("count=%d available=%d sum=%d, want 25, 25, %d", count, available, sum, 25*5000)
	}

	var maxConns int
	if err := pool.QueryRow(context.Background(), `SELECT current_setting('max_connections')::int`).Scan(&maxConns); err != nil {
		t.Fatal(err)
	}
	if maxConns < 200 {
		t.Fatalf("max_connections = %d, want >= 200", maxConns)
	}
	if got := pool.Config().MaxConns; got != 50 {
		t.Fatalf("pool MaxConns = %d, want 50", got)
	}
}
