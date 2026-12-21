// Package catalog reads events, venues and seat layouts from the catalog database.
package catalog

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

const (
	// DefaultPageSize is used when GET /events has no ?limit=.
	DefaultPageSize = 20
	// MaxPageSize caps ?limit= so one request can't read the whole table.
	MaxPageSize = 100
)

var (
	// ErrEventNotFound: no event with this ID.
	ErrEventNotFound = errors.New("event not found")
	// ErrInvalidCursor: the cursor is not one this service handed out.
	ErrInvalidCursor = errors.New("invalid cursor")
)

// EventSummary is one item of the GET /events list.
type EventSummary struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	VenueName string    `json:"venue_name"`
	StartsAt  time.Time `json:"starts_at"`
}

// Page is one page of events. NextCursor is empty on the last page.
type Page struct {
	Items      []EventSummary
	NextCursor string
}

// Venue is where an event happens.
type Venue struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Address string    `json:"address"`
	City    string    `json:"city"`
}

// Event is the full event, for GET /events/{id}.
// The JSON tags are the cache format, not the API response (httpapi has its own types).
type Event struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	StartsAt    time.Time `json:"starts_at"`
	SalesOpenAt time.Time `json:"sales_open_at"`
	Venue       Venue     `json:"venue"`
}

// Seat is one seat of the layout.
type Seat struct {
	ID         uuid.UUID `json:"id"`
	RowLabel   string    `json:"row_label"`
	SeatNumber int32     `json:"seat_number"`
	SeatType   string    `json:"seat_type"`
}
