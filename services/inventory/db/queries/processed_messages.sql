-- name: TryMarkProcessed :execrows
-- Call first, inside the same transaction as handling the Kafka message.
-- 1 row: new message, handle it. 0 rows: already handled, skip it and commit.
INSERT INTO processed_messages (message_id)
VALUES (@message_id)
ON CONFLICT (message_id) DO NOTHING;
