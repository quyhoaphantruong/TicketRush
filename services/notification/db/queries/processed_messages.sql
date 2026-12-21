-- name: TryMarkProcessed :execrows
-- Call first, inside the same transaction as recording the email.
-- 1 row: new message, send it. 0 rows: already sent, skip it.
-- While the transaction is open the new row is locked, so a second delivery of the same
-- message (another pod, after a rebalance) waits here instead of sending in parallel.
INSERT INTO processed_messages (message_id)
VALUES (@message_id)
ON CONFLICT (message_id) DO NOTHING;
