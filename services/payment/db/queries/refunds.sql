-- name: InsertRefund :one
-- One refund per payment. 0 rows: it already exists (a retry, or the webhook was first).
INSERT INTO refunds (payment_id, amount_cents, provider_ref)
VALUES (@payment_id, @amount_cents, @provider_ref)
ON CONFLICT (payment_id) DO NOTHING
RETURNING *;

-- name: GetRefundByPayment :one
SELECT * FROM refunds WHERE payment_id = @payment_id;

-- name: GetRefundByProviderRef :one
SELECT * FROM refunds WHERE provider_ref = @provider_ref;

-- name: SetRefundProviderRef :exec
UPDATE refunds SET provider_ref = @provider_ref, updated_at = now()
WHERE id = @id AND provider_ref IS NULL;

-- name: MarkRefundSucceeded :execrows
UPDATE refunds SET status = 'SUCCEEDED', updated_at = now()
WHERE id = @id AND status = 'PENDING';

-- name: MarkRefundFailed :execrows
UPDATE refunds SET status = 'FAILED', updated_at = now()
WHERE id = @id AND status = 'PENDING';
