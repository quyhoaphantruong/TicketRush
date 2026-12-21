-- name: ListVenueSeats :many
-- The layout, row by row, seats in number order. Served by the (venue_id, row_label, seat_number) unique index.
SELECT id, row_label, seat_number, seat_type
FROM seats
WHERE venue_id = $1
ORDER BY row_label, seat_number;

-- name: CreateSeats :copyfrom
INSERT INTO seats (venue_id, row_label, seat_number, seat_type)
VALUES ($1, $2, $3, $4);
