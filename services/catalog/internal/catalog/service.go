package catalog

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/db"
)

// Service reads the catalog straight from Postgres. Wrap it with cache.Catalog to add Redis.
type Service struct {
	q *db.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{q: db.New(pool)}
}

// ListEvents returns one page of ACTIVE events, ordered by start time.
// limit must already be within 1..MaxPageSize; after is "" for the first page.
func (s *Service) ListEvents(ctx context.Context, limit int, after string) (Page, error) {
	if limit < 1 || limit > MaxPageSize {
		return Page{}, fmt.Errorf("limit %d out of range", limit)
	}
	// One extra row tells us whether there is a next page, without a COUNT.
	fetch := int32(limit + 1)

	var items []EventSummary
	if after == "" {
		rows, err := s.q.ListActiveEvents(ctx, fetch)
		if err != nil {
			return Page{}, fmt.Errorf("list events: %w", err)
		}
		for _, r := range rows {
			items = append(items, EventSummary{ID: r.ID, Name: r.Name, VenueName: r.VenueName, StartsAt: r.StartsAt})
		}
	} else {
		c, err := decodeCursor(after)
		if err != nil {
			return Page{}, err
		}
		rows, err := s.q.ListActiveEventsAfter(ctx, db.ListActiveEventsAfterParams{
			AfterStartsAt: c.StartsAt, AfterID: c.ID, RowLimit: fetch,
		})
		if err != nil {
			return Page{}, fmt.Errorf("list events: %w", err)
		}
		for _, r := range rows {
			items = append(items, EventSummary{ID: r.ID, Name: r.Name, VenueName: r.VenueName, StartsAt: r.StartsAt})
		}
	}

	page := Page{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = encodeCursor(cursor{StartsAt: last.StartsAt.UTC(), ID: last.ID})
	}
	if page.Items == nil {
		page.Items = []EventSummary{}
	}
	return page, nil
}

// GetEvent returns the event and its venue, whatever its status:
// a link to an INACTIVE event should still show it, with its status.
func (s *Service) GetEvent(ctx context.Context, id uuid.UUID) (Event, error) {
	r, err := s.q.GetEventWithVenue(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Event{}, ErrEventNotFound
	}
	if err != nil {
		return Event{}, fmt.Errorf("get event: %w", err)
	}
	return Event{
		ID: r.ID, Name: r.Name, Status: r.Status, StartsAt: r.StartsAt, SalesOpenAt: r.SalesOpenAt,
		Venue: Venue{ID: r.VenueID, Name: r.VenueName, Address: r.VenueAddress, City: r.VenueCity},
	}, nil
}

// ListSeats returns the seat layout of the event's venue, sorted by row, then seat number.
func (s *Service) ListSeats(ctx context.Context, eventID uuid.UUID) ([]Seat, error) {
	ev, err := s.GetEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListVenueSeats(ctx, ev.Venue.ID)
	if err != nil {
		return nil, fmt.Errorf("list seats: %w", err)
	}
	seats := make([]Seat, len(rows))
	for i, r := range rows {
		seats[i] = Seat{ID: r.ID, RowLabel: r.RowLabel, SeatNumber: r.SeatNumber, SeatType: r.SeatType}
	}
	return seats, nil
}
