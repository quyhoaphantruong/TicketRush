-- name: ExpireStaleUserHold :one
-- Step 0 of POST /holds, in the same transaction, just before CreateHold.
-- If this user's ACTIVE hold for the event is past expires_at but the sweeper hasn't run yet,
-- mark it EXPIRED now, so CreateHold doesn't fail with ACTIVE_HOLD_EXISTS. The caller then
-- releases its tickets (ReleaseHoldTickets) and writes HoldExpired to the outbox.
-- No row (pgx.ErrNoRows) means there was nothing to expire. The unique index allows at most one.
-- If the sweeper has this row locked, we wait; Postgres then re-checks status and finds no row.
UPDATE seat_holds
SET status = 'EXPIRED', updated_at = now()
WHERE user_id = @user_id
  AND event_id = @event_id
  AND status = 'ACTIVE'
  AND expires_at < now()
RETURNING *;

-- name: CreateHold :one
-- Step 1 of POST /holds. A unique violation on seat_holds_one_active_per_user_event
-- means the user already has an active hold for this event (409 ACTIVE_HOLD_EXISTS).
INSERT INTO seat_holds (user_id, event_id, seat_ids, idempotency_key, expires_at)
VALUES (@user_id, @event_id, @seat_ids::uuid[], @idempotency_key, now() + interval '10 minutes')
RETURNING *;

-- name: GetHold :one
SELECT * FROM seat_holds WHERE id = @id;

-- name: GetHoldByIdempotencyKey :one
-- A retried POST /holds with the same key returns this hold instead of creating a new one.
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

-- name: GetHoldForUpdate :one
-- DELETE /holds/{id} and ConfirmHold lock the hold row first, then its tickets
-- (the same order as POST /holds), so they never deadlock each other.
SELECT * FROM seat_holds WHERE id = @id FOR UPDATE;

-- name: MarkHoldConfirmed :execrows
-- ConfirmHold, after ConfirmTickets got every seat. Also works for a late payment whose hold is
-- already EXPIRED or RELEASED. 0 rows means it was CONFIRMED before: a retry, so no new event.
UPDATE seat_holds
SET status = 'CONFIRMED', updated_at = now()
WHERE id = @id AND status <> 'CONFIRMED';
