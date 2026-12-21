-- Booking service schema. This database belongs only to the booking service.
-- A booking row is the state of one purchase saga (docs/adr/saga.md).
-- Needs PostgreSQL 13+ (gen_random_uuid is built in).

CREATE TABLE bookings (
    id                  uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id             uuid        NOT NULL,          -- from the user service, no foreign key
    event_id            uuid        NOT NULL,          -- from the catalog service, no foreign key
    hold_id             uuid        NOT NULL,          -- from the inventory service, no foreign key
    status              text        NOT NULL DEFAULT 'PENDING_PAYMENT'
                        CHECK (status IN ('PENDING_PAYMENT', 'CONFIRMED', 'CANCELLED', 'EXPIRED', 'REFUNDED')),
    total_cents         bigint      NOT NULL CHECK (total_cents >= 0),
    currency            char(3)     NOT NULL,
    idempotency_key     text        NOT NULL,
    expires_at          timestamptz NOT NULL,          -- the hold's expires_at: the 10-minute timer
    paid_at             timestamptz,                   -- set when booking learns the payment succeeded
    refund_requested_at timestamptz,                   -- set once RefundPayment was accepted
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    -- One booking per hold: a second POST /bookings for it is HOLD_ALREADY_USED.
    CONSTRAINT bookings_hold_id_key UNIQUE (hold_id),
    CONSTRAINT bookings_user_idempotency_key UNIQUE (user_id, idempotency_key)
);

-- GET /bookings: a user's bookings, newest first, (created_at, id) as the cursor.
CREATE INDEX bookings_user_created ON bookings (user_id, created_at DESC, id DESC);

-- Re-driver: PENDING_PAYMENT bookings past expires_at.
CREATE INDEX bookings_status_expires_at ON bookings (status, expires_at);

-- Re-driver: cancelled after payment, refund not started yet. Usually empty.
CREATE INDEX bookings_refund_due ON bookings (updated_at)
    WHERE status = 'CANCELLED' AND paid_at IS NOT NULL AND refund_requested_at IS NULL;

CREATE TABLE booking_items (
    booking_id  uuid   NOT NULL REFERENCES bookings (id),
    seat_id     uuid   NOT NULL,
    price_cents bigint NOT NULL CHECK (price_cents >= 0), -- copied from GetHold, never from the client
    PRIMARY KEY (booking_id, seat_id)
);

-- Events waiting to be sent to Kafka. Written in the same transaction as the change they describe.
CREATE TABLE outbox (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    aggregate_id uuid        NOT NULL,                 -- the booking ID; used as the Kafka message key
    event_type   text        NOT NULL,                 -- BookingConfirmed, BookingCancelled, ...
    payload      jsonb       NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz
);

CREATE INDEX outbox_unpublished ON outbox (created_at) WHERE published_at IS NULL;

-- Kafka messages this service has already handled, so a redelivered message is skipped.
CREATE TABLE processed_messages (
    message_id   uuid        PRIMARY KEY,
    processed_at timestamptz NOT NULL DEFAULT now()
);
