package catalog_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/catalog"
	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// listAll follows next_cursor until the last page and returns every page's IDs.
func listAll(t *testing.T, svc *catalog.Service, limit int) [][]uuid.UUID {
	t.Helper()
	var pages [][]uuid.UUID
	after := ""
	for range 100 {
		page, err := svc.ListEvents(context.Background(), limit, after)
		if err != nil {
			t.Fatal(err)
		}
		var ids []uuid.UUID
		for _, e := range page.Items {
			ids = append(ids, e.ID)
		}
		pages = append(pages, ids)
		if page.NextCursor == "" {
			return pages
		}
		after = page.NextCursor
	}
	t.Fatal("pagination did not end")
	return nil
}

func TestListEvents_PaginatesWithEqualStartTimes(t *testing.T) {
	pool := testdb.Pool(t)
	testdb.Reset(t, pool)
	svc := catalog.NewService(pool)
	venueID, _ := testdb.SeedVenue(t, pool, 1, 1)

	// 7 events at the same instant and 3 later ones: pages of 3 cut through the tie,
	// which only works if the cursor includes the ID.
	same := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	type ev struct {
		id uuid.UUID
		at time.Time
	}
	var want []ev
	for i := range 10 {
		at := same
		if i >= 7 {
			at = same.Add(time.Duration(i) * time.Hour)
		}
		want = append(want, ev{testdb.SeedEvent(t, pool, venueID, "E", at, "ACTIVE"), at})
	}
	slices.SortFunc(want, func(a, b ev) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return slices.Compare(a.id[:], b.id[:])
	})

	pages := listAll(t, svc, 3)

	if len(pages) != 4 || len(pages[3]) != 1 {
		t.Fatalf("page sizes = %v, want 3,3,3,1", pageSizes(pages))
	}
	got := slices.Concat(pages...)
	for i := range want {
		if got[i] != want[i].id {
			t.Fatalf("item %d = %s, want %s (order by starts_at, id)", i, got[i], want[i].id)
		}
	}
}

func pageSizes(pages [][]uuid.UUID) []int {
	var n []int
	for _, p := range pages {
		n = append(n, len(p))
	}
	return n
}

func TestListEvents_ExactlyOnePageHasNoCursor(t *testing.T) {
	pool := testdb.Pool(t)
	testdb.Reset(t, pool)
	venueID, _ := testdb.SeedVenue(t, pool, 1, 1)
	for i := range 3 {
		testdb.SeedEvent(t, pool, venueID, "E", time.Now().Add(time.Duration(i)*time.Hour), "ACTIVE")
	}

	page, err := catalog.NewService(pool).ListEvents(context.Background(), 3, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 || page.NextCursor != "" {
		t.Fatalf("got %d items, cursor %q; want 3 items and no cursor", len(page.Items), page.NextCursor)
	}
}

func TestListEvents_HidesInactive(t *testing.T) {
	pool := testdb.Pool(t)
	testdb.Reset(t, pool)
	venueID, _ := testdb.SeedVenue(t, pool, 1, 1)
	active := testdb.SeedEvent(t, pool, venueID, "On sale", time.Now().Add(time.Hour), "ACTIVE")
	testdb.SeedEvent(t, pool, venueID, "Draft", time.Now().Add(2*time.Hour), "INACTIVE")

	page, err := catalog.NewService(pool).ListEvents(context.Background(), 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != active {
		t.Fatalf("items = %+v, want only the active event", page.Items)
	}
	if page.Items[0].VenueName == "" {
		t.Error("venue_name is empty")
	}
}

func TestListEvents_Empty(t *testing.T) {
	pool := testdb.Pool(t)
	testdb.Reset(t, pool)

	page, err := catalog.NewService(pool).ListEvents(context.Background(), 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if page.Items == nil || len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatalf("got %+v, want empty non-nil items and no cursor", page)
	}
}

func TestListEvents_BadCursor(t *testing.T) {
	svc := catalog.NewService(testdb.Pool(t))
	for _, c := range []string{"!!!", "bm90IGpzb24", "e30"} { // not base64, "not json", "{}"
		if _, err := svc.ListEvents(context.Background(), 20, c); !errors.Is(err, catalog.ErrInvalidCursor) {
			t.Errorf("cursor %q: err = %v, want ErrInvalidCursor", c, err)
		}
	}
}

func TestGetEvent(t *testing.T) {
	pool := testdb.Pool(t)
	svc := catalog.NewService(pool)
	venueID, _ := testdb.SeedVenue(t, pool, 1, 1)
	startsAt := time.Date(2027, 5, 1, 13, 0, 0, 0, time.UTC)
	id := testdb.SeedEvent(t, pool, venueID, "Swan Lake", startsAt, "INACTIVE")

	ev, err := svc.GetEvent(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	// Inactive events are hidden from the list but can still be opened by ID.
	if ev.ID != id || ev.Name != "Swan Lake" || ev.Status != "INACTIVE" ||
		!ev.StartsAt.Equal(startsAt) || !ev.SalesOpenAt.Equal(startsAt.Add(-24*time.Hour)) {
		t.Errorf("event = %+v", ev)
	}
	if ev.Venue.ID != venueID || ev.Venue.City != "Testville" {
		t.Errorf("venue = %+v", ev.Venue)
	}

	if _, err := svc.GetEvent(context.Background(), uuid.New()); !errors.Is(err, catalog.ErrEventNotFound) {
		t.Errorf("unknown event: err = %v, want ErrEventNotFound", err)
	}
}

func TestListSeats_SortedByRowThenNumber(t *testing.T) {
	pool := testdb.Pool(t)
	svc := catalog.NewService(pool)
	// 12 seats per row: a text sort would put 10, 11, 12 before 2.
	venueID, _ := testdb.SeedVenue(t, pool, 3, 12)
	id := testdb.SeedEvent(t, pool, venueID, "E", time.Now().Add(time.Hour), "ACTIVE")

	seats, err := svc.ListSeats(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(seats) != 36 {
		t.Fatalf("got %d seats, want 36", len(seats))
	}
	for i, s := range seats {
		wantRow, wantNum := string(rune('A'+i/12)), int32(i%12+1)
		if s.RowLabel != wantRow || s.SeatNumber != wantNum {
			t.Fatalf("seat %d = %s%d, want %s%d", i, s.RowLabel, s.SeatNumber, wantRow, wantNum)
		}
	}

	if _, err := svc.ListSeats(context.Background(), uuid.New()); !errors.Is(err, catalog.ErrEventNotFound) {
		t.Errorf("unknown event: err = %v, want ErrEventNotFound", err)
	}
}
