# ADR: Kafka topics, the outbox relay and consumers

## Context

Every service already writes its events to an `outbox` table, in the same transaction as the change the event describes (see [saga.md](saga.md)). Nothing sends them yet. Phase 2 needs them on Kafka, so booking can react to payments and inventory, inventory can free paid seats, and notification can send emails.

Think of the outbox as a letter tray on each desk. Writing the letter and doing the work happen together, so no letter is ever missing. The relay is the postman who empties the trays. The postman may deliver a letter twice, so every reader must be fine with reading the same letter twice.

## Options

- **Publish straight to Kafka from the request.** Simple, but the database commit and the publish can't be atomic: a crash between them loses the event or sends one for a change that rolled back.
- **Transactional outbox + relay (chosen).** The event is committed with the change. A relay publishes it afterwards. Costs: a little delay (a poll interval) and duplicates.
- **Change data capture (Debezium).** Reads the outbox from Postgres's log, no polling. More moving parts; kept as a stretch goal in `plan.md`.

## Decision

**Topics.** One topic per producing service; consumers pick the event types they need.

| Topic | Producer | Events | Consumers |
|---|---|---|---|
| `inventory.events` | inventory | `SeatsHeld`, `SeatsBooked`, `HoldExpired`, `HoldReleased` | booking |
| `booking.events` | booking | `BookingConfirmed`, `BookingCancelled`, `BookingExpired`, `BookingRefunded` | inventory, notification |
| `payment.events` | payment | `PaymentSucceeded`, `PaymentFailed`, `PaymentRefunded` | booking |

Each topic has a dead-letter topic `<topic>.dlq`. Locally every topic has 3 partitions and 1 replica.

**Message.** The value is the outbox `payload` as is: the envelope `{event_id, event_type, aggregate_id, occurred_at, payload}`. The key is `aggregate_id` (the hold, booking or payment ID). Kafka keeps order per partition, so all events about one booking arrive in order. There is no order across bookings, and nothing needs it.

**Relay** (`pkg/outbox`, one goroutine per service, safe with several pods):

1. `BEGIN`
2. Fetch up to N unpublished rows, oldest first, `FOR UPDATE SKIP LOCKED` (two pods never take the same row).
3. Produce them and wait until Kafka has acknowledged all of them.
4. Mark them published, `COMMIT`.

A crash after step 3 and before step 4 means the rows are sent again. That is the at-least-once part. Published rows are deleted after a day.

**Consumers** (`pkg/consume`, one consumer group per service and topic, e.g. `booking`):

- Commit the offset only after the handler succeeded. A crash re-delivers the message.
- The handler dedupes on `event_id` with `processed_messages`, in the same transaction as its change. So the effect happens once, even if the message comes twice.
- A failing message is retried with backoff (5 tries). Then it goes to `<topic>.dlq` with the error, and the consumer moves on, so one bad message can't block a partition forever.
- Unknown event types are skipped. This lets producers add events without breaking anyone.

**Client.** `franz-go`: pure Go, no C library, and it has an in-process fake cluster (`kfake`) for tests. Locally the broker is Redpanda (Kafka-compatible, one small container).

## Consequences

- No event is lost, and no event is sent for a change that rolled back.
- Every consumer must be idempotent. This is already true for booking (`HandleEvent`) and is the rule for new consumers.
- Events arrive a little late: up to one relay interval (default 500 ms).
- A message in a DLQ needs a person: look at it, fix the bug, and replay it. There is no automatic replay yet.
- In Phase 5 this can move to MSK or Strimzi without code changes; only the broker address changes.
