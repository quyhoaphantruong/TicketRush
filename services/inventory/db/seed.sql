-- Phase 1 test data: one event with 100 seats (rows A to J, seats 1 to 10).
-- Until catalog publishes EventPublished, run this by hand.
-- The catalog seed must create its seats with the same IDs: md5('seat-' || n)::uuid.
INSERT INTO tickets (event_id, seat_id, price_cents, currency)
SELECT
    '00000000-0000-0000-0000-000000000001'::uuid,
    md5('seat-' || n)::uuid,
    CASE WHEN n <= 20 THEN 10000 ELSE 5000 END,   -- rows A and B cost more
    'USD'
FROM generate_series(1, 100) AS n
ON CONFLICT DO NOTHING;
