# Chaos test (Phase 2 exit test)

> Kill payment partway through a purchase. The system recovers and the seat is released or confirmed. It never stays in limbo. — `plan.md`, Phase 2

This folder runs many purchases while services are killed and restarted, waits for the saga to finish, then reads the databases and proves that nothing is stuck and no seat was sold twice.

Think of it as a fire drill. People are buying tickets, someone keeps pulling the plug on a random machine, and afterwards an inspector walks through every room with a checklist. The checklist doesn't care what happened during the drill, only that every room ends in an allowed state.

## Run it

```
docker compose --profile app up -d --build     # from the repo root
loadtest/chaos/run.sh
```

`run.sh` does three things:

1. **Seed.** Creates a fresh event with its own seats in the inventory database (one per purchase by default, so buyers compete for seats). Each run has its own event, so old data doesn't get in the way.
2. **Run** (`chaos run`). N buyers, 20 at a time: hold 1–2 seats → create the booking → then, picked at random by weight:
   - `pay`: pay with the dev endpoint `POST /dev/bookings/{id}/pay`, keep the ticket
   - `pay-cancel`: pay, then cancel (paid cancel: inventory must free the BOOKED seats, a refund starts)
   - `unpaid`: walk away; the 10-minute timer must expire the booking
   - `cancel`: cancel before paying

   Every step is retried with the same `Idempotency-Key` while a service is down (up to 90 s). Meanwhile a "chaos monkey" runs `docker compose kill <svc>`, waits 2–10 s, then `docker compose start <svc>`, about every 15 s, for `payment`, `booking` and `inventory`. Services the compose file doesn't define yet are skipped with a note.
3. **Settle and check** (`chaos check -wait 15m`). Re-checks every 10 s until every invariant holds, or 15 minutes have passed. Holds last 10 minutes and the sweeper frees them 2 minutes later, so an unpaid purchase needs about 12 minutes to finish. Then it prints a report and exits `0` (all good), `1` (a broken invariant) or `2` (could not run).

| Env for `run.sh` | Default | |
|---|---|---|
| `PURCHASES` | `200` | Number of buyers |
| `CONCURRENCY` | `20` | Buyers at once |
| `KILL` | `payment,booking,inventory` | Compose services to kill. Add `redpanda` to test the outbox and consumers too. Empty: no chaos |
| `KILL_EVERY` | `15s` | Average time between kills (±50 %) |
| `SETTLE` | `15m` | How long to wait for the system to settle |
| `OUT` | a temp dir | Where the expectations, event ID and report go |

Extra arguments go to `chaos run`, e.g. `run.sh -mix pay=1,unpaid=1 -down-max 30s`. See `go run . run -h` and `go run . check -h`.

## What it checks

All in Postgres, straight from each service's database (`booking`, `inventory`, and `payment` if it exists). Rules are named so the report is easy to grep.

| Rule | The invariant |
|---|---|
| `booking-not-final` | Every booking is `CONFIRMED`, `EXPIRED`, `CANCELLED` or `REFUNDED`. None is left `PENDING_PAYMENT` (the "limbo" the exit test is about). |
| `refund-not-started` | A booking that was paid and then `CANCELLED` has `refund_requested_at`: `RefundPayment` was accepted. |
| `seat-sold-twice` | No seat is in two `CONFIRMED` bookings. |
| `ticket-held-past-expiry` | No ticket is `HELD` after its `held_until` (the sweeper missed it). |
| `ticket-still-held` | No ticket is `HELD` at all: every ticket is `BOOKED` or `AVAILABLE` once the system settled. |
| `hold-not-closed` | No hold is still `ACTIVE` 3 minutes after `expires_at`. |
| `booked-unknown-booking` | Every `BOOKED` ticket names a booking that booking's database has. |
| `booked-not-confirmed` | Every `BOOKED` ticket belongs to a `CONFIRMED` booking (a cancelled paid booking gave its seats back). |
| `booked-seat-not-in-booking` | ... and that booking contains this seat. |
| `confirmed-without-seat` | Every seat of a `CONFIRMED` booking is `BOOKED` for that booking: nobody paid for a seat they don't have. |
| `outbox-unpublished` | No outbox row (any service) is unpublished for more than a minute: the relay caught up after the restarts. |
| `driver-expectation` | What the driver saw is still true: a pay that answered `CONFIRMED` (and no cancel) is still `CONFIRMED`; a cancel that answered 202 is `CANCELLED`/`REFUNDED`; an unpaid booking is never `CONFIRMED`. |

The database already makes some double sales impossible (`tickets` has one row per seat, with a status check). The checker looks across the two databases, which no constraint can.

`-event` limits bookings, tickets and holds to one event (`run.sh` passes the seeded one). The outbox check always covers the whole database.

## What a pass proves

- **No limbo.** Every purchase ended, even when booking, inventory or payment died in the middle of it. The re-driver, the sweeper, idempotent retries and the Kafka consumers finished the work after the restart.
- **No double sale, no lost seat.** Inventory and booking agree on who owns every seat, across two databases, after crashes in between "call" and "record".
- **No lost events.** Each outbox was drained after the restarts (at-least-once delivery from the relay).

It doesn't prove the absence of every bug: it is a random test, so run it a few times and with more purchases. A failed run prints the IDs; look them up with `GET /api/v1/bookings/{id}`, in the logs (`docker compose logs booking | grep <id>`) and in Redpanda Console (http://localhost:8090), including the `.dlq` topics.

## Known limits

- **Fake payments.** While booking uses its in-memory fake payments (`DEV_FAKE_PAYMENTS=true`), killing `booking` forgets every payment. A purchase that paid before the kill and cancels after it can't be refunded (`RefundPayment` answers "no payment"), and the run fails with `refund-not-started`. That is the fake's limit, not the saga's. The real payment service keeps payments in its own database, but the driver can't use it yet (next point). Until then, `KILL=payment,inventory` gives a clean signal.
- **`payment` and the dev pay endpoint.** The driver pays through `POST /dev/bookings/{id}/pay`, which exists only with `DEV_FAKE_PAYMENTS=true`. In that mode booking never calls the payment service, so killing `payment` tests nothing. Testing it needs another way to pay, for example a small fake Stripe server that the payment service talks to.
- **Timing.** A run takes the purchases plus up to `SETTLE`. Use `-mix pay=1,pay-cancel=1,cancel=1` (no `unpaid`) and `SETTLE=3m` for a quicker run. A purchase abandoned after its hold (a step that gave up) still needs the 12 minutes before the sweeper frees its seats.

## Test the checker on its own

The checker doesn't need the services, only Postgres. Its tests create throwaway databases (`chaos_check_test_<pid>_*`) on the compose Postgres from the services' real migrations, write a settled system plus one kind of damage per case, check that exactly the right rules fire, and drop the databases. The driver is tested against a fake HTTP shop that fails every 4th request.

```
docker compose up -d postgres                  # from the repo root
cd loadtest/chaos && go test ./...
```

Run the check by hand at any time (`BOOKING_DB_URL`, `INVENTORY_DB_URL`, `PAYMENT_DB_URL` override the localhost defaults):

```
cd loadtest/chaos && go run . check                       # whole databases, once
go run . check -event <event id> -wait 5m                 # one event, until it settles
```
