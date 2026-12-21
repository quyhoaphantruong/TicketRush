-- name: InsertOutboxEvent :exec
-- Always call this inside the same transaction as the change the event describes.
-- pkg/outbox (the relay) publishes the rows to payment.events.
INSERT INTO outbox (aggregate_id, event_type, payload)
VALUES (@aggregate_id, @event_type, @payload);
