-- Phase 1 test data: one venue with 100 seats (rows A to J, seats 1 to 10) and one active event.
-- Matches services/inventory/db/seed.sql: the same event ID, and seat n has ID md5('seat-' || n)::uuid,
-- where n = 1..100 runs A1..A10, B1..B10, ... J10 (rows A and B are the VIP rows inventory prices higher).
-- Safe to re-run (ON CONFLICT DO NOTHING).
INSERT INTO venues (id, name, address, city)
VALUES ('00000000-0000-0000-0000-0000000000a1', 'Saigon Opera House', '7 Lam Son Square, District 1', 'Ho Chi Minh City')
ON CONFLICT DO NOTHING;

INSERT INTO seats (id, venue_id, row_label, seat_number, seat_type)
SELECT
    md5('seat-' || n)::uuid,
    '00000000-0000-0000-0000-0000000000a1'::uuid,
    chr(ascii('A') + (n - 1) / 10),          -- 1..10 -> A, 11..20 -> B, ...
    (n - 1) % 10 + 1,                        -- 1..10 within each row
    CASE WHEN n <= 20 THEN 'VIP' ELSE 'STANDARD' END
FROM generate_series(1, 100) AS n
ON CONFLICT DO NOTHING;

INSERT INTO events (id, venue_id, name, starts_at, sales_open_at, status)
VALUES ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000a1',
        'Swan Lake', '2027-03-20T13:00:00Z', '2026-12-01T03:00:00Z', 'ACTIVE')
ON CONFLICT DO NOTHING;
