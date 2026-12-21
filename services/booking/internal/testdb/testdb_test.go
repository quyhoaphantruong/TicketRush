package testdb_test

import (
	"context"
	"os"
	"testing"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

func TestMigrated(t *testing.T) {
	var n int
	err := testdb.Pool(t).QueryRow(context.Background(), `
		SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'public'
		  AND table_name IN ('bookings', 'booking_items', 'outbox', 'processed_messages')`).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Fatalf("found %d of 4 tables", n)
	}
}
