-- A seat counts as free when it is AVAILABLE, or HELD by a hold whose time is over
-- (held_until has passed). The sweeper tidies those up later; correctness never waits for it.

-- name: CreateTickets :copyfrom
-- Creates one ticket per seat when an event is published. COPY is fast enough for 50k seats.
INSERT INTO tickets (event_id, seat_id, price_cents, currency)
VALUES (@event_id, @seat_id, @price_cents, @currency);

-- name: GetAvailability :many
-- GET /events/{id}/availability.
SELECT
    seat_id,
    price_cents,
    currency,
    (status = 'AVAILABLE' OR (status = 'HELD' AND held_until < now()))::boolean AS available
FROM tickets
WHERE event_id = @event_id
ORDER BY seat_id;

-- name: HoldTickets :many
-- Step 2 of POST /holds, in the same transaction as CreateHold.
-- If fewer rows come back than seats were requested, ROLLBACK and call ListUnavailableSeats.
-- Rows are locked in seat_id order, so two overlapping holds cannot deadlock each other.
-- FOR UPDATE re-checks the WHERE clause after waiting, so a seat taken meanwhile drops out.
-- The Go code must reject duplicate seat IDs first, or the row count will not match.
WITH free AS (
    SELECT t.event_id, t.seat_id
    FROM tickets t
    WHERE t.event_id = @event_id
      AND t.seat_id = ANY(@seat_ids::uuid[])
      AND (t.status = 'AVAILABLE' OR (t.status = 'HELD' AND t.held_until < now()))
    ORDER BY t.seat_id
    FOR UPDATE
)
UPDATE tickets
SET status     = 'HELD',
    hold_id    = @hold_id,
    held_until = sqlc.arg(expires_at)::timestamptz + interval '2 minutes',
    updated_at = now()
FROM free
WHERE tickets.event_id = free.event_id
  AND tickets.seat_id = free.seat_id
RETURNING tickets.seat_id, tickets.price_cents, tickets.currency;

-- name: ListUnavailableSeats :many
-- After a failed hold: the seats that are taken (409 SEAT_TAKEN, details.seat_ids).
-- If this returns nothing, the request had seats that do not exist in the event (400 INVALID_SEATS).
SELECT seat_id FROM tickets
WHERE event_id = @event_id
  AND seat_id = ANY(@seat_ids::uuid[])
  AND NOT (status = 'AVAILABLE' OR (status = 'HELD' AND held_until < now()));

-- name: ConfirmTickets :execrows
-- gRPC ConfirmHold, after the payment succeeded. Books every seat of the hold.
-- It also covers a late payment: the seat may still be held by this hold, released, or held
-- by someone whose time is over. Calling it twice is safe (already BOOKED for this booking).
-- If rows != number of seats, ROLLBACK and answer SEATS_LOST, so the booking gets refunded.
WITH claimable AS (
    SELECT t.event_id, t.seat_id
    FROM tickets t
    WHERE t.event_id = @event_id
      AND t.seat_id = ANY(@seat_ids::uuid[])
      AND (   (t.status = 'HELD' AND t.hold_id = @hold_id)
           OR  t.status = 'AVAILABLE'
           OR (t.status = 'HELD' AND t.held_until < now())
           OR (t.status = 'BOOKED' AND t.booking_id = @booking_id))
    ORDER BY t.seat_id
    FOR UPDATE
)
UPDATE tickets
SET status     = 'BOOKED',
    hold_id    = @hold_id,
    booking_id = @booking_id,
    held_until = NULL,
    updated_at = now()
FROM claimable
WHERE tickets.event_id = claimable.event_id
  AND tickets.seat_id = claimable.seat_id;

-- name: ReleaseHoldTickets :execrows
-- DELETE /holds/{id}, an unpaid booking cancelled, or the sweeper expiring a hold.
-- Only touches seats that still belong to this hold, never seats someone else took over.
-- Locks in seat_id order like HoldTickets: a plain UPDATE locks in any order, and could
-- deadlock with a new hold taking over the same expired seats.
WITH mine AS (
    SELECT t.event_id, t.seat_id
    FROM tickets t
    WHERE t.hold_id = @hold_id AND t.status = 'HELD'
    ORDER BY t.seat_id
    FOR UPDATE
)
UPDATE tickets
SET status = 'AVAILABLE', hold_id = NULL, held_until = NULL, updated_at = now()
FROM mine
WHERE tickets.event_id = mine.event_id
  AND tickets.seat_id = mine.seat_id
  AND tickets.status = 'HELD';

-- name: ReleaseBookedTickets :execrows
-- A paid booking was cancelled (BookingCancelled with paid: true; the refund happens in the
-- payment service). Locks in seat_id order, like ReleaseHoldTickets, so it can't deadlock
-- with a hold or a confirm on the same seats.
WITH booked AS (
    SELECT t.event_id, t.seat_id
    FROM tickets t
    WHERE t.booking_id = @booking_id AND t.status = 'BOOKED'
    ORDER BY t.seat_id
    FOR UPDATE
)
UPDATE tickets
SET status = 'AVAILABLE', hold_id = NULL, booking_id = NULL, updated_at = now()
FROM booked
WHERE tickets.event_id = booked.event_id
  AND tickets.seat_id = booked.seat_id
  AND tickets.status = 'BOOKED';

-- name: GetSeatPrices :many
-- Rebuilds the total of an idempotent replay of POST /holds. Prices are fixed per seat,
-- so this works even after the hold has expired or been booked.
SELECT seat_id, price_cents, currency FROM tickets
WHERE event_id = sqlc.arg(event_id)
  AND seat_id = ANY(sqlc.arg(seat_ids)::uuid[])
ORDER BY seat_id;
