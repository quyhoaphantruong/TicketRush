-- Catalog service schema. This database belongs only to the catalog service.
-- Mostly read: events, the venues they happen in, and each venue's fixed seat layout.

CREATE TABLE venues (
    id      uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name    text NOT NULL,
    address text NOT NULL,
    city    text NOT NULL
);

-- A venue's seats. Inventory uses the same seat IDs for its tickets (no foreign key across services).
CREATE TABLE seats (
    id          uuid    PRIMARY KEY DEFAULT gen_random_uuid(),
    venue_id    uuid    NOT NULL REFERENCES venues (id),
    row_label   text    NOT NULL CHECK (row_label <> ''),
    seat_number integer NOT NULL CHECK (seat_number > 0),
    seat_type   text    NOT NULL DEFAULT 'STANDARD',   -- e.g. STANDARD, VIP
    UNIQUE (venue_id, row_label, seat_number)          -- also serves the layout query's ORDER BY
);

CREATE TABLE events (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    venue_id      uuid        NOT NULL REFERENCES venues (id),
    name          text        NOT NULL,
    starts_at     timestamptz NOT NULL,
    sales_open_at timestamptz NOT NULL,
    status        text        NOT NULL DEFAULT 'INACTIVE'
                  CHECK (status IN ('ACTIVE', 'INACTIVE')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    CHECK (sales_open_at <= starts_at)
);

-- GET /events: keyset pagination over active events, ordered by (starts_at, id).
CREATE INDEX events_active_starts_at_id ON events (starts_at, id) WHERE status = 'ACTIVE';
CREATE INDEX events_venue_id ON events (venue_id);
