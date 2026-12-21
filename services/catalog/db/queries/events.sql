-- name: ListActiveEvents :many
-- First page of GET /events. Fetch limit+1 rows to know whether there is a next page.
SELECT e.id, e.name, e.starts_at, v.name AS venue_name
FROM events e
JOIN venues v ON v.id = e.venue_id
WHERE e.status = 'ACTIVE'
ORDER BY e.starts_at, e.id
LIMIT $1;

-- name: ListActiveEventsAfter :many
-- Next pages: the row comparison lets Postgres start right after the cursor in events_active_starts_at_id.
SELECT e.id, e.name, e.starts_at, v.name AS venue_name
FROM events e
JOIN venues v ON v.id = e.venue_id
WHERE e.status = 'ACTIVE'
  AND (e.starts_at, e.id) > (sqlc.arg(after_starts_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY e.starts_at, e.id
LIMIT sqlc.arg(row_limit);

-- name: GetEventWithVenue :one
SELECT e.id, e.name, e.status, e.starts_at, e.sales_open_at,
       v.id AS venue_id, v.name AS venue_name, v.address AS venue_address, v.city AS venue_city
FROM events e
JOIN venues v ON v.id = e.venue_id
WHERE e.id = $1;

-- name: CreateEvent :one
INSERT INTO events (venue_id, name, starts_at, sales_open_at, status)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;
