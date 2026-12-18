package hold

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/db"
)

const eventTypeSeatsHeld = "SeatsHeld"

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

// insertSeatsHeld writes the SeatsHeld event in the hold's transaction (transactional outbox):
// the event exists if and only if the hold commits.
func insertSeatsHeld(ctx context.Context, q *db.Queries, sh db.SeatHold) error {
	body, err := json.Marshal(envelope{
		EventID:     uuid.New(),
		EventType:   eventTypeSeatsHeld,
		AggregateID: sh.ID,
		OccurredAt:  time.Now().UTC(),
		Payload: seatsHeldPayload{
			HoldID:    sh.ID,
			UserID:    sh.UserID,
			EventID:   sh.EventID,
			SeatIDs:   sh.SeatIds,
			ExpiresAt: sh.ExpiresAt.UTC(),
		},
	})
	if err != nil {
		return fmt.Errorf("marshal %s: %w", eventTypeSeatsHeld, err)
	}
	if err := q.InsertOutboxEvent(ctx, db.InsertOutboxEventParams{
		AggregateID: sh.ID,
		EventType:   eventTypeSeatsHeld,
		Payload:     body,
	}); err != nil {
		return fmt.Errorf("insert outbox event: %w", err)
	}
	return nil
}
