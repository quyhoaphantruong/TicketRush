package catalog_test

import (
	"context"
	"crypto/md5"
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/catalog"
	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/testdb"
)

// seatID is inventory's seed formula, md5('seat-' || n)::uuid, worked out in Go.
func seatID(n int) uuid.UUID {
	return uuid.UUID(md5.Sum([]byte(fmt.Sprintf("seat-%d", n))))
}

// db/seed.sql must give seats the IDs inventory's seed sells tickets for.
func TestSeedMatchesInventory(t *testing.T) {
	pool := testdb.Pool(t)
	testdb.Reset(t, pool)
	sql, err := os.ReadFile("../../db/seed.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second run must be a no-op, not an error
		if _, err := pool.Exec(context.Background(), string(sql)); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	eventID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	seats, err := catalog.NewService(pool).ListSeats(context.Background(), eventID)
	if err != nil {
		t.Fatal(err)
	}
	if len(seats) != 100 {
		t.Fatalf("got %d seats, want 100", len(seats))
	}
	for i, s := range seats {
		n := i + 1 // layout order A1..A10, B1..B10, ... is inventory's n = 1..100
		want := fmt.Sprintf("%c%d", 'A'+(n-1)/10, (n-1)%10+1)
		if got := fmt.Sprintf("%s%d", s.RowLabel, s.SeatNumber); got != want || s.ID != seatID(n) {
			t.Fatalf("seat n=%d is %s %s, want %s %s", n, got, s.ID, want, seatID(n))
		}
		if wantVIP := n <= 20; (s.SeatType == "VIP") != wantVIP {
			t.Errorf("seat %s type %s", want, s.SeatType)
		}
	}
}
