package hold

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/db"
)

const (
	eventTypeSeatsHeld    = "SeatsHeld"
	eventTypeHoldExpired  = "HoldExpired"
	eventTypeHoldReleased = "HoldReleased"
	eventTypeSeatsBooked  = "SeatsBooked"
)

// envelope is the shape of every message this service puts on Kafka.
// EventID lets consumers skip a message that is delivered twice.
type envelope struct {
	EventID     uuid.UUID `json:"event_id"`
	EventType   string    `json:"event_type"`
	AggregateID uuid.UUID `json:"aggregate_id"`
	OccurredAt  time.Time `json:"occurred_at"`
	Payload     any       `json:"payload"`
}

type seatsHeldPayload struct {
	HoldID    uuid.UUID   `json:"hold_id"`
	UserID    uuid.UUID   `json:"user_id"`
	EventID   uuid.UUID   `json:"event_id"`
	SeatIDs   []uuid.UUID `json:"seat_ids"`
	ExpiresAt time.Time   `json:"expires_at"`
}

type holdExpiredPayload struct {
	HoldID  uuid.UUID   `json:"hold_id"`
	UserID  uuid.UUID   `json:"user_id"`
	EventID uuid.UUID   `json:"event_id"`
	SeatIDs []uuid.UUID `json:"seat_ids"`
}

type seatsBookedPayload struct {
	HoldID    uuid.UUID   `json:"hold_id"`
	BookingID uuid.UUID   `json:"booking_id"`
	UserID    uuid.UUID   `json:"user_id"`
	EventID   uuid.UUID   `json:"event_id"`
	SeatIDs   []uuid.UUID `json:"seat_ids"`
}

// insertSeatsHeld writes the SeatsHeld event in the hold's transaction (transactional outbox):
// the event exists if and only if the hold commits.
func insertSeatsHeld(ctx context.Context, q *db.Queries, sh db.SeatHold) error {
	return insertOutbox(ctx, q, eventTypeSeatsHeld, sh.ID, seatsHeldPayload{
		HoldID:    sh.ID,
		UserID:    sh.UserID,
		EventID:   sh.EventID,
		SeatIDs:   sh.SeatIds,
		ExpiresAt: sh.ExpiresAt.UTC(),
	})
}

// insertHoldExpired writes the HoldExpired event in the same transaction that expires the hold.
// POST /holds (a user's own stale hold) and the sweeper both use it, so both publish the same shape.
func insertHoldExpired(ctx context.Context, q *db.Queries, sh db.SeatHold) error {
	return insertOutbox(ctx, q, eventTypeHoldExpired, sh.ID, holdExpiredPayload{
		HoldID:  sh.ID,
		UserID:  sh.UserID,
		EventID: sh.EventID,
		SeatIDs: sh.SeatIds,
	})
}

// insertHoldReleased writes the HoldReleased event when the user gives a hold up early
// (DELETE /holds/{id}). Same payload as HoldExpired: the seats are free again.
func insertHoldReleased(ctx context.Context, q *db.Queries, sh db.SeatHold) error {
	return insertOutbox(ctx, q, eventTypeHoldReleased, sh.ID, holdExpiredPayload{
		HoldID:  sh.ID,
		UserID:  sh.UserID,
		EventID: sh.EventID,
		SeatIDs: sh.SeatIds,
	})
}

// insertSeatsBooked writes the SeatsBooked event when ConfirmHold books the seats.
func insertSeatsBooked(ctx context.Context, q *db.Queries, sh db.SeatHold, bookingID uuid.UUID) error {
	return insertOutbox(ctx, q, eventTypeSeatsBooked, sh.ID, seatsBookedPayload{
		HoldID:    sh.ID,
		BookingID: bookingID,
		UserID:    sh.UserID,
		EventID:   sh.EventID,
		SeatIDs:   sh.SeatIds,
	})
}

// insertOutbox wraps payload in the envelope and adds it to the outbox.
func insertOutbox(ctx context.Context, q *db.Queries, eventType string, aggregateID uuid.UUID, payload any) error {
	body, err := json.Marshal(envelope{
		EventID:     uuid.New(),
		EventType:   eventType,
		AggregateID: aggregateID,
		OccurredAt:  time.Now().UTC(),
		Payload:     payload,
	})
	if err != nil {
		return fmt.Errorf("marshal %s: %w", eventType, err)
	}
	if err := q.InsertOutboxEvent(ctx, db.InsertOutboxEventParams{
		AggregateID: aggregateID,
		EventType:   eventType,
		Payload:     body,
	}); err != nil {
		return fmt.Errorf("insert outbox event: %w", err)
	}
	return nil
}
