-- Payment service schema. This database belongs only to the payment service.
-- One payment per booking: every internal call is keyed by booking_id (docs/adr/saga.md).
-- Needs PostgreSQL 13+ (gen_random_uuid is built in).

CREATE TABLE payments (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    booking_id     uuid        NOT NULL,              -- from the booking service, no foreign key
    amount_cents   bigint      NOT NULL CHECK (amount_cents >= 0),
    -- ISO 4217. 'XXX' ("no currency") for a booking cancelled before CreatePayment ran.
    currency       char(3)     NOT NULL,
    -- PENDING: waiting for the user. FAILED: a card was declined; not final, the user may
    -- try another one. SUCCEEDED: the money arrived. REFUNDED: it went back.
    -- CANCELLED: the user can no longer pay (booking's timer or the user cancelled).
    status         text        NOT NULL DEFAULT 'PENDING'
                   CHECK (status IN ('PENDING', 'SUCCEEDED', 'FAILED', 'CANCELLED', 'REFUNDED')),
    -- The Stripe idempotency key used to create the PaymentIntent (the booking ID).
    idempotency_key text       NOT NULL,
    provider_ref   text,                              -- Stripe PaymentIntent ID (pi_...)
    -- Handed to the browser for Stripe's card form. Not an API key: it can only confirm
    -- this one PaymentIntent. Kept so CreatePayment can answer a retry with the same value.
    client_secret  text,
    paid_at        timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT payments_booking_id_key UNIQUE (booking_id),
    CONSTRAINT payments_provider_ref_key UNIQUE (provider_ref)
);

-- One full refund per payment (partial refunds are out of scope).
CREATE TABLE refunds (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    payment_id   uuid        NOT NULL REFERENCES payments (id),
    amount_cents bigint      NOT NULL CHECK (amount_cents >= 0),
    status       text        NOT NULL DEFAULT 'PENDING'
                 CHECK (status IN ('PENDING', 'SUCCEEDED', 'FAILED')),
    provider_ref text,                                -- Stripe Refund ID (re_...)
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT refunds_payment_id_key UNIQUE (payment_id),
    CONSTRAINT refunds_provider_ref_key UNIQUE (provider_ref)
);

-- Events waiting to be sent to Kafka (payment.events). Written in the same transaction as
-- the change they describe; pkg/outbox publishes them. Same shape in every service.
CREATE TABLE outbox (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    aggregate_id uuid        NOT NULL,                 -- the payment ID; used as the Kafka message key
    event_type   text        NOT NULL,                 -- PaymentSucceeded, PaymentFailed, PaymentRefunded
    payload      jsonb       NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz
);

CREATE INDEX outbox_unpublished ON outbox (created_at) WHERE published_at IS NULL;

-- Stripe webhook events already handled, so a redelivered one is skipped. Stripe event
-- IDs are strings (evt_...), not UUIDs, hence text.
CREATE TABLE processed_messages (
    message_id   text        PRIMARY KEY,
    processed_at timestamptz NOT NULL DEFAULT now()
);
