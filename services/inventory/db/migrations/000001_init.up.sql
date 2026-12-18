-- Inventory service schema. This database belongs only to the inventory service.
-- Needs PostgreSQL 13+ (gen_random_uuid is built in).

CREATE TABLE seat_holds (
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         uuid        NOT NULL,              -- from the user service, no foreign key
    event_id        uuid        NOT NULL,              -- from the catalog service, no foreign key
    seat_ids        uuid[]      NOT NULL,              -- the seats in this hold, kept after they are released
    status          text        NOT NULL DEFAULT 'ACTIVE'
                    CHECK (status IN ('ACTIVE', 'CONFIRMED', 'RELEASED', 'EXPIRED')),
    idempotency_key text        NOT NULL,
    expires_at      timestamptz NOT NULL,              -- what the user sees (10 minutes)
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, idempotency_key)
);

-- One active hold per user per event. A second hold fails with a unique violation (ACTIVE_HOLD_EXISTS).
CREATE UNIQUE INDEX seat_holds_one_active_per_user_event
    ON seat_holds (user_id, event_id) WHERE status = 'ACTIVE';

-- Lets the sweeper find expired holds quickly.
CREATE INDEX seat_holds_active_expires_at
    ON seat_holds (expires_at) WHERE status = 'ACTIVE';

CREATE TABLE tickets (
    event_id    uuid        NOT NULL,
    seat_id     uuid        NOT NULL,
    price_cents bigint      NOT NULL CHECK (price_cents >= 0),
    currency    char(3)     NOT NULL,
    status      text        NOT NULL DEFAULT 'AVAILABLE'
                CHECK (status IN ('AVAILABLE', 'HELD', 'BOOKED')),
    hold_id     uuid        REFERENCES seat_holds (id),
    held_until  timestamptz,                           -- expires_at + 2 minutes grace
    booking_id  uuid,                                  -- from the booking service, no foreign key
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (event_id, seat_id),
    -- The database refuses any row whose columns don't match its status.
    CHECK (
        (status = 'AVAILABLE' AND hold_id IS NULL     AND held_until IS NULL     AND booking_id IS NULL)
     OR (status = 'HELD'      AND hold_id IS NOT NULL AND held_until IS NOT NULL AND booking_id IS NULL)
     OR (status = 'BOOKED'    AND booking_id IS NOT NULL AND held_until IS NULL)
    )
);

CREATE INDEX tickets_hold_id    ON tickets (hold_id)    WHERE hold_id IS NOT NULL;
CREATE INDEX tickets_booking_id ON tickets (booking_id) WHERE booking_id IS NOT NULL;

-- Events waiting to be sent to Kafka. Written in the same transaction as the change they describe.
CREATE TABLE outbox (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    aggregate_id uuid        NOT NULL,                 -- e.g. the hold ID; used as the Kafka message key
    event_type   text        NOT NULL,                 -- SeatsHeld, SeatsBooked, HoldExpired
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
