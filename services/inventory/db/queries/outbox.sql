-- name: InsertOutboxEvent :exec
-- Always call this inside the same transaction as the change the event describes.
INSERT INTO outbox (aggregate_id, event_type, payload)
VALUES (@aggregate_id, @event_type, @payload);

-- name: FetchUnpublished :many
-- Used by the outbox relay goroutine, inside a transaction:
-- fetch, publish to Kafka, MarkPublished, COMMIT.
-- SKIP LOCKED lets several pods run the relay without sending the same row twice.
SELECT * FROM outbox
WHERE published_at IS NULL
ORDER BY created_at
LIMIT @batch_size
FOR UPDATE SKIP LOCKED;

-- name: MarkPublished :exec
UPDATE outbox SET published_at = now()
WHERE id = ANY(@ids::uuid[]);

-- name: DeletePublishedBefore :execrows
-- Housekeeping, so the table does not grow forever.
DELETE FROM outbox
WHERE published_at IS NOT NULL AND published_at < @before;
