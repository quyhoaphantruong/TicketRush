-- name: InsertBooking :one
INSERT INTO bookings (id, user_id, event_id, hold_id, total_cents, currency, idempotency_key, expires_at)
VALUES (@id, @user_id, @event_id, @hold_id, @total_cents, @currency, @idempotency_key, @expires_at)
RETURNING *;

-- name: InsertBookingItem :exec
INSERT INTO booking_items (booking_id, seat_id, price_cents)
VALUES (@booking_id, @seat_id, @price_cents);

-- name: GetBooking :one
SELECT * FROM bookings WHERE id = @id;

-- name: GetBookingForUpdate :one
-- Waits for whoever else is working on this booking (e.g. the re-driver).
SELECT * FROM bookings WHERE id = @id FOR UPDATE;

-- name: GetBookingByIdempotencyKey :one
SELECT * FROM bookings WHERE user_id = @user_id AND idempotency_key = @idempotency_key;

-- name: GetBookingByHoldID :one
SELECT * FROM bookings WHERE hold_id = @hold_id;

-- name: ListBookingItems :many
SELECT * FROM booking_items WHERE booking_id = ANY(@booking_ids::uuid[]) ORDER BY booking_id, seat_id;

-- name: ListUserBookings :many
-- Newest first. The first page passes a NULL cursor; the row comparison lets Postgres
-- start right after the cursor in bookings_user_created.
SELECT * FROM bookings
WHERE user_id = @user_id
  AND (sqlc.narg(event_id)::uuid IS NULL OR event_id = sqlc.narg(event_id)::uuid)
  AND (sqlc.narg(after_created_at)::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY created_at DESC, id DESC
LIMIT @page_size;

-- name: SetStatus :execrows
-- Compare-and-set: 0 rows means someone else already moved the booking. Do nothing.
UPDATE bookings SET status = @to_status, updated_at = now()
WHERE id = @id AND status = @from_status;

-- name: SetStatusPaid :execrows
-- Compare-and-set for the steps that learned the payment succeeded.
UPDATE bookings SET status = @to_status, paid_at = COALESCE(paid_at, now()), updated_at = now()
WHERE id = @id AND status = @from_status;

-- name: MarkRefundRequested :execrows
UPDATE bookings SET refund_requested_at = now(), updated_at = now()
WHERE id = @id AND paid_at IS NOT NULL AND refund_requested_at IS NULL;

-- name: ClaimExpiredBooking :one
-- Re-driver: one PENDING_PAYMENT booking past its timer. The caller keeps the row lock
-- while it calls payment and inventory, and SKIP LOCKED lets other pods take other rows.
-- skip_ids are the ones that already failed in this pass.
SELECT * FROM bookings
WHERE status = 'PENDING_PAYMENT' AND expires_at <= now()
  AND NOT (id = ANY(@skip_ids::uuid[]))
ORDER BY expires_at
LIMIT 1
FOR UPDATE SKIP LOCKED;

-- name: ClaimRefundDue :one
-- Re-driver: a paid booking that was cancelled but whose refund was never started.
SELECT * FROM bookings
WHERE status = 'CANCELLED' AND paid_at IS NOT NULL AND refund_requested_at IS NULL
  AND NOT (id = ANY(@skip_ids::uuid[]))
ORDER BY updated_at
LIMIT 1
FOR UPDATE SKIP LOCKED;
