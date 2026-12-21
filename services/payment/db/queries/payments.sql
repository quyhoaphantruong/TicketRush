-- name: ReservePayment :one
-- Step 1 of CreatePayment, before Stripe is called: claim the booking's payment row.
-- 0 rows (pgx.ErrNoRows): a payment for this booking already exists; read it instead.
INSERT INTO payments (booking_id, amount_cents, currency, idempotency_key)
VALUES (@booking_id, @amount_cents, @currency, @idempotency_key)
ON CONFLICT (booking_id) DO NOTHING
RETURNING *;

-- name: InsertCancelledPayment :one
-- CancelPayment for a booking that never created a payment: remember it as cancelled, so
-- a late CreatePayment can't start one. 0 rows: a payment appeared meanwhile.
INSERT INTO payments (booking_id, amount_cents, currency, idempotency_key, status)
VALUES (@booking_id, 0, 'XXX', @idempotency_key, 'CANCELLED')
ON CONFLICT (booking_id) DO NOTHING
RETURNING *;

-- name: GetPaymentByBooking :one
SELECT * FROM payments WHERE booking_id = @booking_id;

-- name: GetPaymentByProviderRef :one
SELECT * FROM payments WHERE provider_ref = @provider_ref;

-- name: GetPaymentForUpdate :one
SELECT * FROM payments WHERE id = @id FOR UPDATE;

-- name: SetIntent :one
-- Step 2 of CreatePayment, after Stripe created the PaymentIntent.
-- 0 rows: the payment was cancelled while Stripe was being called.
UPDATE payments
SET provider_ref = @provider_ref, client_secret = @client_secret, updated_at = now()
WHERE id = @id AND status <> 'CANCELLED'
RETURNING *;

-- name: AttachProviderRef :exec
-- A webhook found the payment through the PaymentIntent's metadata before CreatePayment
-- recorded the PaymentIntent ID (a crash, or a very fast payment).
UPDATE payments SET provider_ref = @provider_ref, updated_at = now()
WHERE id = @id AND provider_ref IS NULL;

-- Status changes are compare-and-set: 0 rows means someone else already moved it.

-- name: MarkPaymentSucceeded :execrows
UPDATE payments SET status = 'SUCCEEDED', paid_at = now(), updated_at = now()
WHERE id = @id AND status IN ('PENDING', 'FAILED');

-- name: MarkPaymentFailed :execrows
-- Not final: the user may try another card until booking's timer cancels the payment.
UPDATE payments SET status = 'FAILED', updated_at = now()
WHERE id = @id AND status IN ('PENDING', 'FAILED');

-- name: MarkPaymentCancelled :execrows
UPDATE payments SET status = 'CANCELLED', updated_at = now()
WHERE id = @id AND status IN ('PENDING', 'FAILED');

-- name: MarkPaymentRefunded :execrows
UPDATE payments SET status = 'REFUNDED', updated_at = now()
WHERE id = @id AND status = 'SUCCEEDED';

-- name: MarkPaymentCancelledNoIntent :execrows
-- CancelPayment while CreatePayment hasn't recorded a PaymentIntent. 0 rows: one was
-- recorded meanwhile (or the status moved); read the payment again.
UPDATE payments SET status = 'CANCELLED', updated_at = now()
WHERE id = @id AND status IN ('PENDING', 'FAILED') AND provider_ref IS NULL;
