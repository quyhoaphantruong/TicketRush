-- name: CreateHold :one
-- Step 1 of POST /holds. A unique violation on seat_holds_one_active_per_user_event
-- means the user already has an active hold for this event (409 ACTIVE_HOLD_EXISTS).
INSERT INTO seat_holds (user_id, event_id, seat_ids, idempotency_key, expires_at)
VALUES (@user_id, @event_id, @seat_ids::uuid[], @idempotency_key, now() + interval '10 minutes')
RETURNING *;

-- name: GetHold :one
SELECT * FROM seat_holds WHERE id = @id;

-- name: GetHoldByIdempotencyKey :one
-- A retried POST /holds with the same key returns this hold i nstead of creating a new one.
SELECT * FROM seat_holds
WHERE user_id = @user_id AND idempotency_key = @idempotency_key;

-- name: ClaimExpiredHolds :many
-- Used by the sweeper goroutine. Takes holds whose 2-minute grace period is over.
-- SKIP LOCKED: if another inventory pod is already handling a hold, skip it.
SELECT * FROM seat_holds
WHERE status = 'ACTIVE'
  AND expires_at < now() - interval '2 minutes'
ORDER BY expires_at
LIMIT @batch_size
FOR UPDATE SKIP LOCKED;

-- name: FinishHold :execrows
-- Moves an ACTIVE hold to CONFIRMED, RELEASED or EXPIRED.
-- 0 rows means the hold was not ACTIVE any more, so someone else already finished it.
UPDATE seat_holds
SET status = @status, updated_at = now()
WHERE id = @id AND status = 'ACTIVE';
